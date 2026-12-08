package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Each configured origin is a dedicated DBX Web instance with its own
// storage and credentials. The mapping is operator-only and keyed by the
// immutable account ID; no browser-provided origin or account selects it.
type nativeSpec struct {
	Origin   string
	Password string
}

type nativeWorker struct {
	origin   string
	password string
	client   *http.Client
	slot     chan struct{}
	cookie   string // only accessed while holding slot
}

type nativeDirectory map[string]*nativeWorker

func loadNative(path string) (nativeDirectory, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open DBX worker secret")
	}
	defer f.Close()
	const limit = 256 << 10
	payload, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(payload) > limit {
		return nil, errors.New("invalid DBX worker secret size")
	}
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	var items map[string]nativeSpec
	if d.Decode(&items) != nil || items == nil || len(items) > maxUsers || d.Decode(&struct{}{}) != io.EOF {
		return nil, errors.New("invalid DBX worker configuration")
	}
	result := make(nativeDirectory)
	origins, passwords := map[string]bool{}, map[string]bool{}
	transport := &http.Transport{MaxIdleConns: 32, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, DisableCompression: true}
	client := &http.Client{
		Transport:     transport,
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for id, item := range items {
		u, err := url.Parse(item.Origin)
		if err != nil || !idValid(id, 16) || u.Hostname() == "" || u.User != nil ||
			(u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") ||
			u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			!validPassword(item.Password) {
			return nil, errors.New("invalid DBX worker entry")
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		key := host + ":" + port
		if origins[key] || passwords[item.Password] {
			return nil, errors.New("DBX workers must have distinct addresses and credentials")
		}
		origins[key], passwords[item.Password] = true, true
		result[id] = &nativeWorker{origin: u.Scheme + "://" + u.Host, password: item.Password, client: client, slot: make(chan struct{}, 1)}
	}
	return result, nil
}

const nativePrefix = "/api/team/native/"

var nativeID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

func nativeRoute(r *http.Request) (string, bool) {
	path := strings.TrimPrefix(r.URL.Path, nativePrefix)
	if r.URL.RawPath != "" || strings.Contains(path, "%") {
		return "", false
	}
	method := r.Method
	if path == "connections" && method == "GET" {
		return "/api/connection/list", true
	}
	if path == "saved-sql" && (method == "GET" || method == "POST") ||
		path == "history" && method == "GET" {
		return "/api/" + path, true
	}
	id, ok := strings.CutPrefix(path, "saved-sql/")
	if ok && id != "folders" && nativeID.MatchString(id) && (method == "GET" || method == "DELETE") {
		return "/api/saved-sql/" + id, true
	}
	return "", false
}

type connectionSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"db_type"`
}

type historySummary struct {
	ID         string `json:"id"`
	SQL        string `json:"sql"`
	ExecutedAt string `json:"executed_at"`
	Success    bool   `json:"success"`
}

// Never hand raw connection configuration or MCP detail fields to the team UI.
func projectList[T any](body []byte) ([]byte, error) {
	var rows []T
	if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
		return nil, errors.New("invalid DBX list")
	}
	return json.Marshal(rows)
}

func (worker *nativeWorker) send(ctx context.Context, method, path string, body []byte, cookie string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, worker.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "dbx_session", Value: cookie})
	}
	return worker.client.Do(req)
}

func (worker *nativeWorker) authenticate(ctx context.Context) bool {
	payload, _ := json.Marshal(map[string]string{"password": worker.password})
	res, err := worker.send(ctx, "POST", "/api/auth/login", payload, "")
	if err != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != 200 {
		return false
	}
	for _, c := range res.Cookies() {
		if c.Name == "dbx_session" && nativeID.MatchString(c.Value) {
			worker.cookie = c.Value
			return true
		}
	}
	return false
}

const savedFilePrefix = "/api/saved-sql/"

var savedFileVersion = regexp.MustCompile(`^"[0-9a-f]{64}"$`)

func fileETag(payload []byte) string {
	return fmt.Sprintf(`"%x"`, sha256.Sum256(payload))
}

func checkedFilePath(method, path string, body []byte) string {
	if method == "DELETE" && strings.HasPrefix(path, savedFilePrefix) {
		return path
	}
	if method != "POST" || path != "/api/saved-sql" {
		return ""
	}
	// Match Rust's exact JSON field name; Go's case-insensitive struct
	// decoding must not validate a different ID from the actual upstream write.
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["id"], &id) != nil ||
		!nativeID.MatchString(id) || id == "folders" {
		return ""
	}
	return savedFilePrefix + id
}

// The caller holds the worker's serial slot throughout check and mutation.
// This coordinates team requests, not a separate operator writing directly to DBX.
func (worker *nativeWorker) checkFileVersion(ctx context.Context, path, match, absent string) (int, string) {
	res, err := worker.send(ctx, "GET", path, nil, worker.cookie)
	if err != nil {
		return 503, "workspace_worker_unavailable"
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		worker.cookie = ""
		return 503, "workspace_worker_unavailable"
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if res.StatusCode != 200 || err != nil || len(body) > 4<<20 {
		return 502, "invalid_workspace_response"
	}
	var file *struct {
		ID      string `json:"id"`
		Default bool   `json:"isDefaultQuery"`
	}
	if json.Unmarshal(body, &file) != nil || (file != nil && savedFilePrefix+file.ID != path) {
		return 502, "invalid_workspace_response"
	}
	if absent == "*" && file == nil {
		return 0, ""
	}
	if file == nil || absent == "*" || file.Default || match != fileETag(body) {
		return 412, "saved_sql_changed"
	}
	return 0, ""
}

func (s *service) serveNative(w http.ResponseWriter, r *http.Request, user account) {
	path, ok := nativeRoute(r)
	if !ok || r.URL.RawQuery != "" {
		failure(w, 404, "route_not_enabled")
		return
	}
	if r.Method != "GET" && user.Role == "viewer" {
		s.recordAudit(r, user.ID, user.ID, "native.saved_sql.write", "denied")
		failure(w, 403, "forbidden")
		return
	}
	worker := s.native[user.ID]
	if worker == nil {
		if path == "/api/saved-sql" || strings.HasPrefix(path, savedFilePrefix) {
			s.localLibrary(w, r, user, path, stageFile)
			return
		}
		failure(w, 503, "workspace_worker_unavailable")
		return
	}
	var body []byte
	if r.Method == "POST" {
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" {
			failure(w, 415, "json_required")
			return
		}
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
		if err != nil || !json.Valid(body) {
			failure(w, 400, "invalid_input")
			return
		}
	}
	match, absent := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
	checkPath := ""
	if r.Method != "GET" && (match != "" || absent != "") {
		checkPath = checkedFilePath(r.Method, path, body)
		if checkPath == "" || (absent != "" && (absent != "*" || r.Method != "POST" || match != "")) ||
			(match != "" && !savedFileVersion.MatchString(match)) {
			failure(w, 400, "invalid_input")
			return
		}
	}
	select {
	case worker.slot <- struct{}{}:
		defer func() { <-worker.slot }()
	default:
		failure(w, 429, "workspace_busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var res *http.Response
	for attempt := 0; ; attempt++ {
		if worker.cookie == "" && !worker.authenticate(ctx) {
			failure(w, 503, "workspace_worker_unavailable")
			return
		}
		// Login can take time; recheck after every worker login. In-flight
		// operations are not rolled back.
		s.mu.Lock()
		current, valid := s.current(r)
		s.mu.Unlock()
		if !valid || current != user {
			failure(w, 401, "login_required")
			return
		}
		if checkPath != "" {
			if status, code := worker.checkFileVersion(ctx, checkPath, match, absent); status != 0 {
				s.recordAudit(r, user.ID, user.ID, "native.saved_sql.write", "rejected")
				failure(w, status, code)
				return
			}
			s.mu.Lock()
			current, valid := s.current(r)
			s.mu.Unlock()
			if !valid || current != user {
				failure(w, 401, "login_required")
				return
			}
		}
		var err error
		res, err = worker.send(ctx, r.Method, path, body, worker.cookie)
		if err != nil {
			failure(w, 503, "workspace_worker_unavailable")
			return
		}
		if res.StatusCode != 401 {
			break
		}
		worker.cookie = ""
		_ = res.Body.Close()
		// Restart can invalidate a worker session. Retry reads at most once;
		// never automatically send a change a second time.
		if attempt != 0 || r.Method != "GET" {
			failure(w, 503, "workspace_worker_unavailable")
			return
		}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200:
		mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
		b, readErr := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
		if err != nil || mt != "application/json" || readErr != nil || len(b) > 4<<20 || !json.Valid(b) {
			failure(w, 502, "invalid_workspace_response")
			return
		}
		switch path {
		case "/api/connection/list":
			b, err = projectList[connectionSummary](b)
		case "/api/history":
			b, err = projectList[historySummary](b)
		}
		if err != nil {
			failure(w, 502, "invalid_workspace_response")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && strings.HasPrefix(path, savedFilePrefix) && string(bytes.TrimSpace(b)) != "null" {
			w.Header().Set("ETag", fileETag(b))
		}
		_, _ = w.Write(b)
		action := "native.saved_sql.read"
		switch {
		case path == "/api/history":
			action = "native.history.read"
		case path == "/api/connection/list":
			action = "native.connections.read"
		case r.Method == "POST":
			action = "native.saved_sql.save"
		case r.Method == "DELETE":
			action = "native.saved_sql.delete"
		}
		s.recordAudit(r, user.ID, user.ID, action, "success")
	case 400, 415, 422:
		failure(w, 400, "invalid_input")
	default:
		failure(w, 502, "workspace_operation_failed")
	}
}
