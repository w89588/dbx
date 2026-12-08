// dbx-team is the single-instance team control plane. It never falls back to
// the legacy shared DBX session or a shared workspace.
package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const sessionCookie = "dbx_team_session"
const iter = 600000
const maxUsers = 256

var (
	nameRE       = regexp.MustCompile(`^[a-z][a-z0-9_.-]{2,39}$`)
	errConflict  = errors.New("conflict")
	errForbidden = errors.New("forbidden")
)

type account struct {
	ID      string `json:"id"`
	Name    string `json:"username"`
	Role    string `json:"role"`
	Enabled bool   `json:"enabled"`
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
}
type publicAccount struct {
	ID      string `json:"id"`
	Name    string `json:"username"`
	Role    string `json:"role"`
	Enabled bool   `json:"enabled"`
}

func (a account) public() publicAccount { return publicAccount{a.ID, a.Name, a.Role, a.Enabled} }

type stateFile struct {
	Version int                `json:"version"`
	Users   map[string]account `json:"users"`
}
type session struct {
	username string
	expires  time.Time
}
type service struct {
	mu           sync.Mutex
	libraryLocks sync.Map // immutable account ID -> *sync.Mutex
	dir, origin  string
	secure       bool
	users        map[string]account
	sessions     map[[32]byte]session
	failures     map[string]loginBudget
	hashSlots    chan struct{}
	dummy        account
	native       nativeDirectory
	workbench    *workbenchAssets
	audit        *slog.Logger
	querySources querySources
	queryAccess  queryGrants
	querySlots   chan struct{}
}
type loginBudget struct {
	used  int
	reset time.Time
}

func randomHex(size int) string {
	bytes := make([]byte, size)
	if _, err := rand.Read(bytes); err != nil {
		panic("secure random unavailable")
	}
	return hex.EncodeToString(bytes)
}
func hashPassword(password, salt string) ([]byte, error) {
	b, e := hex.DecodeString(salt)
	if e != nil || len(b) != 16 {
		return nil, errors.New("invalid salt")
	}
	return pbkdf2.Key(sha256.New, password, b, iter, 32)
}
func validPassword(p string) bool { return len(p) >= 14 && len(p) <= 256 }
func validRole(role string) bool  { return role == "admin" || role == "editor" || role == "viewer" }

func newAccount(name, password, role string) (account, error) {
	if !nameRE.MatchString(name) || !validPassword(password) || !validRole(role) {
		return account{}, errors.New("invalid account input")
	}
	a := account{ID: randomHex(16), Name: name, Role: role, Enabled: true, Salt: randomHex(16)}
	h, e := hashPassword(password, a.Salt)
	if e != nil {
		return account{}, e
	}
	a.Hash = hex.EncodeToString(h)
	return a, nil
}
func stageFile(path string, data []byte) (string, error) {
	f, e := os.CreateTemp(filepath.Dir(path), ".dbx-temp-*")
	if e != nil {
		return "", e
	}
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	c := f.Close()
	if e == nil {
		e = c
	}
	if e != nil {
		_ = os.Remove(f.Name())
		return "", e
	}
	return f.Name(), nil
}
func atomicFile(path string, data []byte) error {
	tmp, err := stageFile(path, data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}
func (s *service) persist(next map[string]account) error {
	b, e := json.Marshal(stateFile{1, next})
	if e != nil {
		return e
	}
	if e = atomicFile(filepath.Join(s.dir, "accounts.json"), b); e != nil {
		return e
	}
	s.users = next
	return nil
}
func idValid(id string, size int) bool {
	b, e := hex.DecodeString(id)
	return e == nil && len(b) == size && id == strings.ToLower(id)
}
func openService(dir, origin, bootstrapFile string) (*service, error) {
	u, e := url.Parse(origin)
	if e != nil || u.User != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil, errors.New("DBX_TEAM_ORIGIN must be the exact HTTPS public origin, or loopback HTTP for local tests")
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	s := &service{dir: dir, origin: origin, secure: u.Scheme == "https", sessions: make(map[[32]byte]session), failures: make(map[string]loginBudget), hashSlots: make(chan struct{}, 2)}
	s.dummy, e = newAccount("dummy", randomHex(32), "viewer")
	if e != nil {
		return nil, e
	}
	path := filepath.Join(dir, "accounts.json")
	file, e := os.Open(path)
	if errors.Is(e, os.ErrNotExist) {
		if bootstrapFile == "" {
			return nil, errors.New("new team instance requires an admin password file")
		}
		f, e := os.Open(bootstrapFile)
		if e != nil {
			return nil, errors.New("cannot read admin password file")
		}
		b, e := io.ReadAll(io.LimitReader(f, 1025))
		f.Close()
		if e != nil || len(b) > 1024 {
			return nil, errors.New("invalid admin password file")
		}
		a, e := newAccount("admin", strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), "admin")
		if e != nil {
			return nil, e
		}
		if e = s.persist(map[string]account{"admin": a}); e != nil {
			return nil, e
		}
		return s, nil
	}
	if e != nil {
		return nil, e
	}
	defer file.Close()
	b, e := io.ReadAll(io.LimitReader(file, 1<<20))
	if e != nil {
		return nil, e
	}
	var st stateFile
	if e = json.Unmarshal(b, &st); e != nil || st.Version != 1 || len(st.Users) > maxUsers {
		return nil, errors.New("invalid persisted accounts")
	}
	admins := 0
	ids := map[string]bool{}
	for k, a := range st.Users {
		if k != a.Name || !nameRE.MatchString(k) || !idValid(a.ID, 16) || !idValid(a.Salt, 16) || !idValid(a.Hash, 32) || !validRole(a.Role) || ids[a.ID] {
			return nil, errors.New("invalid persisted account")
		}
		ids[a.ID] = true
		if a.Enabled && a.Role == "admin" {
			admins++
		}
	}
	if admins == 0 {
		return nil, errors.New("no enabled administrator")
	}
	s.users = st.Users
	return s, nil
}
func copyUsers(src map[string]account) map[string]account {
	out := make(map[string]account, len(src))
	for k, a := range src {
		out[k] = a
	}
	return out
}
func (s *service) allowAttempt(r *http.Request) bool {
	host, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil {
		host = r.RemoteAddr
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, b := range s.failures {
		if !now.Before(b.reset) {
			delete(s.failures, k)
		}
	}
	b := s.failures[host]
	if b.used >= 12 || (b.used == 0 && len(s.failures) >= 2048) {
		return false
	}
	if b.used == 0 {
		b.reset = now.Add(time.Minute)
	}
	b.used++
	s.failures[host] = b
	return true
}
func (s *service) setCookie(w http.ResponseWriter, token string) {
	h := &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode, MaxAge: 8 * 60 * 60}
	if token == "" {
		h.MaxAge = -1
	}
	http.SetCookie(w, h)
}
func userToken(r *http.Request) ([32]byte, bool) {
	c, e := r.Cookie(sessionCookie)
	if e != nil || !idValid(c.Value, 32) {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(c.Value)), true
}

// A browser workspace marker is not a credential. Domain separation keeps
// the authenticated session key out of browser JS and request headers.
func workspaceContext(key [32]byte) string {
	s := sha256.Sum256(append([]byte("dbx-team/browser-context/v1:"), key[:]...))
	return hex.EncodeToString(s[:])
}

// Caller holds the state lock. Only the session's stored subject selects the workspace.
func (s *service) current(r *http.Request) (account, bool) {
	id, ok := userToken(r)
	if !ok {
		return account{}, false
	}
	a, ok := s.sessions[id]
	if !ok || !time.Now().Before(a.expires) {
		delete(s.sessions, id)
		return account{}, false
	}
	u, ok := s.users[a.username]
	return u, ok && u.Enabled
}
func (s *service) revoke(name string) {
	for k, v := range s.sessions {
		if v.username == name {
			delete(s.sessions, k)
		}
	}
}
func response(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func failure(w http.ResponseWriter, code int, message string) {
	response(w, code, map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	if strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0] != "application/json" {
		failure(w, 415, "json_required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(&struct{}{}) != io.EOF {
		failure(w, 400, "invalid_input")
		return false
	}
	return true
}
func (s *service) login(w http.ResponseWriter, r *http.Request) {
	var data struct{ Username, Password string }
	if !decode(w, r, &data, 4096) {
		return
	}
	if len(data.Password) > 256 || len(data.Username) > 40 {
		failure(w, 401, "invalid_login")
		return
	}
	if !s.allowAttempt(r) {
		failure(w, 429, "retry_later")
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		failure(w, 429, "retry_later")
		return
	}
	name := strings.ToLower(strings.TrimSpace(data.Username))
	s.mu.Lock()
	a, real := s.users[name]
	s.mu.Unlock()
	if !real {
		a = s.dummy
	}
	want, _ := hex.DecodeString(a.Hash)
	have, e := hashPassword(data.Password, a.Salt)
	if e != nil || subtle.ConstantTimeCompare(want, have) != 1 || !real || !a.Enabled {
		failure(w, 401, "invalid_login")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Password/role state is rechecked after the expensive verification.
	if s.users[name] != a {
		failure(w, 401, "invalid_login")
		return
	}
	now := time.Now()
	for k, v := range s.sessions {
		if !now.Before(v.expires) {
			delete(s.sessions, k)
		}
	}
	if previous, ok := userToken(r); ok {
		delete(s.sessions, previous)
	}
	if len(s.sessions) >= 4096 {
		failure(w, 429, "retry_later")
		return
	}
	token := randomHex(32)
	s.sessions[sha256.Sum256([]byte(token))] = session{name, now.Add(8 * time.Hour)}
	s.recordAudit(r, a.ID, a.ID, "session.login", "success")
	s.setCookie(w, token)
	response(w, 200, a.public())
}
func (s *service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	if r.Method != "GET" && r.Header.Get("Origin") != s.origin {
		failure(w, 403, "origin_not_allowed")
		return
	}
	path := r.URL.Path
	if r.Method == "GET" && path == "/healthz" {
		response(w, 200, map[string]bool{"ok": true})
		return
	}
	if r.Method == "POST" && path == "/api/team/login" {
		s.login(w, r)
		return
	}
	if r.Method == "GET" && path == "/" {
		s.workbench.servePage(w)
		return
	}
	if s.workbench.serveAsset(w, r) {
		return
	}
	if r.Method == "GET" && path == "/app.js" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(browserScript)
		return
	}
	// A tab may still display session A after another tab's login replaced the
	// shared cookie with session B. Bind its requests to the context it loaded.
	if expected := r.Header.Get("X-DBX-Team-Context"); expected != "" {
		if key, ok := userToken(r); ok && subtle.ConstantTimeCompare(
			[]byte(expected), []byte(workspaceContext(key))) != 1 {
			failure(w, http.StatusConflict, "workspace_session_changed")
			return
		}
	}
	if strings.HasPrefix(path, nativePrefix) {
		s.mu.Lock()
		user, ok := s.current(r)
		s.mu.Unlock()
		if !ok {
			failure(w, 401, "login_required")
			return
		}
		s.serveNative(w, r, user)
		return
	}
	if path == "/api/team/query/run" && r.Method == "POST" {
		s.mu.Lock()
		user, ok := s.current(r)
		s.mu.Unlock()
		if !ok {
			failure(w, 401, "login_required")
			return
		}
		s.selectQuery(w, r, user)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.current(r)
	if !ok {
		failure(w, 401, "login_required")
		return
	}
	switch {
	case r.Method == "POST" && path == "/api/team/logout":
		k, _ := userToken(r)
		delete(s.sessions, k)
		s.recordAudit(r, user.ID, user.ID, "session.logout", "success")
		s.setCookie(w, "")
		response(w, 200, map[string]bool{"ok": true})
	case r.Method == "POST" && path == "/api/team/password":
		s.changePassword(w, r, user)
	case r.Method == "GET" && path == "/api/team/me":
		key, _ := userToken(r)
		response(w, 200, struct {
			publicAccount
			Context string `json:"workspace_context"`
		}{user.public(), workspaceContext(key)})
	case path == "/api/team/workspace":
		s.workspace(w, r, user)
	case path == "/api/team/query/sources" && r.Method == "GET":
		response(w, 200, s.queryList(user, false))
	case path == "/api/team/query/grants" && (r.Method == "GET" || r.Method == "PATCH"):
		s.queryAdmin(w, r, user)
	case path == "/api/team/users" && (r.Method == "GET" || r.Method == "POST" || r.Method == "PATCH"):
		if user.Role != "admin" {
			s.recordAudit(r, user.ID, "", "accounts.manage", "denied")
			failure(w, 403, "administrator_required")
			return
		}
		s.manage(w, r, user)
	default:
		failure(w, 404, "route_not_enabled")
	}
}
func (s *service) manage(w http.ResponseWriter, r *http.Request, actor account) {
	if r.Method == "GET" {
		list := make([]publicAccount, 0, len(s.users))
		for _, a := range s.users {
			list = append(list, a.public())
		}
		response(w, 200, list)
		return
	}
	if r.Method == "POST" {
		var item struct{ Username, Password, Role string }
		if !decode(w, r, &item, 4096) {
			return
		}
		name := strings.ToLower(strings.TrimSpace(item.Username))
		if _, ok := s.users[name]; ok || len(s.users) >= maxUsers {
			failure(w, 409, errConflict.Error())
			return
		}
		a, e := newAccount(name, item.Password, item.Role)
		if e != nil {
			failure(w, 400, "invalid_account")
			return
		}
		next := copyUsers(s.users)
		next[name] = a
		if e = s.persist(next); e != nil {
			failure(w, 500, "persist_failed")
			return
		}
		s.recordAudit(r, actor.ID, a.ID, "accounts.create", "success")
		response(w, 201, a.public())
		return
	}
	var change struct {
		Username, Role string
		Enabled        *bool
	}
	if !decode(w, r, &change, 4096) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(change.Username))
	a, ok := s.users[name]
	if !ok {
		failure(w, 404, "account_not_found")
		return
	}
	if change.Role != "" {
		if !validRole(change.Role) {
			failure(w, 400, "invalid_role")
			return
		}
		a.Role = change.Role
	}
	if change.Enabled != nil {
		a.Enabled = *change.Enabled
	}
	if a == s.users[name] {
		response(w, 200, a.public())
		return
	}
	next := copyUsers(s.users)
	next[name] = a
	admins := 0
	for _, v := range next {
		if v.Enabled && v.Role == "admin" {
			admins++
		}
	}
	if admins == 0 {
		s.recordAudit(r, actor.ID, a.ID, "accounts.update", "denied_last_admin")
		failure(w, 409, "last_admin")
		return
	}
	if e := s.persist(next); e != nil {
		failure(w, 500, "persist_failed")
		return
	}
	s.revoke(name)
	s.recordAudit(r, actor.ID, a.ID, "accounts.update", "success")
	response(w, 200, a.public())
}
func (s *service) changePassword(w http.ResponseWriter, r *http.Request, u account) {
	var data struct {
		Old string `json:"old_password"`
		New string `json:"new_password"`
	}
	if !decode(w, r, &data, 4096) {
		return
	}
	if len(data.Old) > 256 || !validPassword(data.New) || data.Old == data.New {
		failure(w, 400, "invalid_password")
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		failure(w, 429, "retry_later")
		return
	}
	expected, _ := hex.DecodeString(u.Hash)
	supplied, e := hashPassword(data.Old, u.Salt)
	if e != nil || subtle.ConstantTimeCompare(expected, supplied) != 1 {
		failure(w, 403, "invalid_password")
		return
	}
	u.Salt = randomHex(16)
	h, e := hashPassword(data.New, u.Salt)
	if e != nil {
		failure(w, 500, "persist_failed")
		return
	}
	u.Hash = hex.EncodeToString(h)
	next := copyUsers(s.users)
	next[u.Name] = u
	if e = s.persist(next); e != nil {
		failure(w, 500, "persist_failed")
		return
	}
	s.revoke(u.Name)
	s.recordAudit(r, u.ID, u.ID, "accounts.password_change", "success")
	s.setCookie(w, "")
	response(w, 200, map[string]bool{"ok": true})
}
func (s *service) workspace(w http.ResponseWriter, r *http.Request, u account) {
	type prefs struct {
		DraftSQL string `json:"draft_sql"`
	}
	var p prefs
	root := filepath.Join(s.dir, "workspaces", u.ID)
	path := filepath.Join(root, "scratch.json")
	switch r.Method {
	case "GET":
		b, e := os.ReadFile(path)
		if e == nil && json.Unmarshal(b, &p) != nil {
			failure(w, 500, "workspace_unavailable")
			return
		}
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			failure(w, 500, "workspace_unavailable")
			return
		}
		response(w, 200, p)
	case "PUT":
		if u.Role == "viewer" {
			failure(w, 403, errForbidden.Error())
			return
		}
		if !decode(w, r, &p, 128<<10) {
			return
		}
		b, e := json.Marshal(p)
		if e != nil {
			failure(w, 500, "persist_failed")
			return
		}
		if e = os.MkdirAll(root, 0700); e == nil {
			e = atomicFile(path, b)
		}
		if e != nil {
			failure(w, 500, "persist_failed")
			return
		}
		response(w, 200, p)
	default:
		failure(w, 405, "method_not_allowed")
	}
}
func main() {
	root := os.Getenv("DBX_TEAM_DATA_DIR")
	if root == "" {
		root = "/team-data"
	}
	addr := os.Getenv("DBX_TEAM_LISTEN")
	if addr == "" {
		addr = ":4224"
	}
	if os.Getenv("DBX_DISABLE_PASSWORD") != "" || os.Getenv("DBX_PASSWORD") != "" || os.Getenv("DBX_WEB_MCP_TOKEN") != "" || os.Getenv("DBX_WEB_MCP_TOKEN_FILE") != "" {
		log.Fatal("legacy authentication and MCP configuration are incompatible with this team preview")
	}
	lock, e := lockVolume(root)
	if e != nil {
		log.Fatal(e)
	}
	defer lock.Close()
	s, e := openService(root, os.Getenv("DBX_TEAM_ORIGIN"), os.Getenv("DBX_TEAM_ADMIN_PASSWORD_FILE"))
	if e != nil {
		log.Fatal(e)
	}
	s.native, e = loadNative(os.Getenv("DBX_TEAM_WORKERS_FILE"))
	if e != nil {
		log.Fatal(e)
	}
	if e = s.loadQuery(os.Getenv("DBX_TEAM_MYSQL_SOURCES_FILE")); e != nil {
		log.Fatal(e)
	}
	s.workbench, e = loadWorkbench(os.Getenv("DBX_TEAM_WORKBENCH_DIR"))
	if e != nil {
		log.Fatal(e)
	}
	s.audit = slog.New(slog.NewJSONHandler(os.Stdout, nil))
	h := http.Server{Addr: addr, Handler: http.HandlerFunc(s.serveHTTP), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	log.Fatal(fmt.Errorf("team listener stopped: %w", h.ListenAndServe()))
}
