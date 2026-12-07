package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNativeWorkspaceBoundaries(t *testing.T) {
	s, dir := setup(t)
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "alice", "editor")
	create(t, s, admin, "bob", "viewer")
	a, b := signIn(t, s, "alice", pass), signIn(t, s, "bob", pass)
	sensitive := "server-session-not-for-browser-123"
	build := func(user, password string) *httptest.Server {
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := r.Cookie(sessionCookie); err == nil || r.Header.Get("Origin") != "" {
				t.Error("browser credentials or headers were forwarded")
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/auth/login" {
				var input map[string]string
				_ = json.NewDecoder(r.Body).Decode(&input)
				if r.Method != "POST" || input["password"] != password {
					w.WriteHeader(401)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "dbx_session", Value: sensitive})
				_, _ = w.Write([]byte("{}"))
				return
			}
			cookie, err := r.Cookie("dbx_session")
			if err != nil || cookie.Value != sensitive {
				w.WriteHeader(401)
				return
			}
			if !strings.HasPrefix(r.URL.Path, "/api/saved-sql") && r.URL.Path != "/api/history" && r.URL.Path != "/api/connection/list" {
				t.Errorf("unexpected worker call: %s", r.URL.Path)
			}
			http.SetCookie(w, &http.Cookie{Name: "dbx_session", Value: sensitive})
			switch r.URL.Path {
			case "/api/history":
				_, _ = w.Write([]byte("[{\"sql\":\"" + user + "\",\"mcp_request_json\":\"not-for-browser\"}]"))
				return
			case "/api/connection/list":
				_, _ = w.Write([]byte("[{\"name\":\"" + user + "\",\"password\":\"not-for-browser\",\"connection_string\":\"not-for-browser\"}]"))
				return
			}
			_, _ = w.Write([]byte("{\"workspace\":\"" + user + "\"}"))
		}))
		t.Cleanup(h.Close)
		return h
	}
	const pwAlice, pwBob = "long-individual-alice", "long-individual-bob"
	wa, wb := build("alice", pwAlice), build("bob", pwBob)
	cfg := filepath.Join(dir, "workers.json")
	specs := map[string]nativeSpec{s.users["alice"].ID: {Origin: wa.URL, Password: pwAlice}, s.users["bob"].ID: {Origin: wb.URL, Password: pwBob}}
	write := func() {
		encoded, _ := json.Marshal(specs)
		if err := os.WriteFile(cfg, encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	var err error
	s.native, err = loadNative(cfg)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, req(s, "GET", nativePrefix+"saved-sql", "", "", nil), 401)
	expect(t, req(s, "GET", nativePrefix+"saved-sql", "", "", admin), 503)
	for _, test := range []struct {
		cookie *http.Cookie
		user   string
	}{{a, "alice"}, {b, "bob"}} {
		for _, route := range []string{"saved-sql", "saved-sql/same-id", "history", "connections"} {
			result := req(s, "GET", nativePrefix+route, "", "", test.cookie)
			expect(t, result, 200)
			if !strings.Contains(result.Body.String(), "\""+test.user+"\"") || strings.Contains(result.Body.String(), "not-for-browser") || len(result.Result().Cookies()) != 0 {
				t.Fatal("incorrect worker response or escaped worker cookie")
			}
		}
	}
	expect(t, req(s, "POST", nativePrefix+"saved-sql", "{}", domain, a), 200)
	expect(t, req(s, "POST", nativePrefix+"saved-sql", "{}", domain, b), 403)
	expect(t, req(s, "DELETE", nativePrefix+"saved-sql/same-id", "", domain, b), 403)
	expect(t, req(s, "POST", nativePrefix+"saved-sql", "{}", "https://other.test", a), 403)
	for _, route := range []string{"auth/login", "query/execute", "saved-sql/folders", "saved-sql/a%2Fb", "saved-sql?owner=bob", "connection/save", "history/save", "mcp"} {
		expect(t, req(s, "GET", nativePrefix+route, "", "", a), 404)
	}
	expect(t, req(s, "PATCH", "/api/team/users", `{"username":"alice","enabled":false}`, domain, admin), 200)
	expect(t, req(s, "GET", nativePrefix+"history", "", "", a), 401)
	expect(t, req(s, "GET", nativePrefix+"history", "", "", b), 200)
	specs[s.users["bob"].ID] = nativeSpec{Origin: wa.URL, Password: pwBob}
	write()
	if _, err := loadNative(cfg); err == nil {
		t.Fatal("duplicated worker origin accepted")
	}
	specs[s.users["bob"].ID] = nativeSpec{Origin: wb.URL, Password: pwAlice}
	write()
	if _, err := loadNative(cfg); err == nil {
		t.Fatal("duplicated worker password accepted")
	}
}

func TestWorkerRenewsOnlyReads(t *testing.T) {
	s, _ := setup(t)
	c := signIn(t, s, "admin", pass)
	var expected, logins, writes atomic.Int32
	expected.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		good := string(rune('a' + expected.Load()))
		if r.URL.Path == "/api/auth/login" {
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "dbx_session", Value: good})
			_, _ = w.Write([]byte("{}"))
			return
		}
		if r.Method == "POST" {
			writes.Add(1)
		}
		cookie, err := r.Cookie("dbx_session")
		if err != nil || cookie.Value != good {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	s.native = nativeDirectory{s.users["admin"].ID: {
		origin: server.URL, password: pass, client: server.Client(), slot: make(chan struct{}, 1),
	}}
	p := nativePrefix + "saved-sql"
	expect(t, req(s, "GET", p, "", "", c), 200)
	expected.Add(1)
	expect(t, req(s, "GET", p, "", "", c), 200)
	if logins.Load() != 2 {
		t.Fatal("stale read should trigger exactly one login")
	}
	expected.Add(1)
	expect(t, req(s, "POST", p, "{}", domain, c), 503)
	if logins.Load() != 2 || writes.Load() != 1 {
		t.Fatal("stale write was replayed")
	}
}

func TestWorkerDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect followed")
	}))
	defer target.Close()
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer worker.Close()
	path := filepath.Join(t.TempDir(), "worker")
	b, _ := json.Marshal(map[string]nativeSpec{strings.Repeat("a", 32): {Origin: worker.URL, Password: pass}})
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := loadNative(path)
	if err != nil {
		t.Fatal(err)
	}
	if d[strings.Repeat("a", 32)].authenticate(t.Context()) {
		t.Fatal("redirect logged in")
	}
}

func TestConditionalSavedFileUsesExactUpstreamIdentifier(t *testing.T) {
	got := checkedFilePath("POST", "/api/saved-sql", []byte(`{"id":"actual", "ID":"different"}`))
	if got != "/api/saved-sql/actual" {
		t.Fatal("conditional check must use the ID decoded by DBX")
	}
	for _, body := range []string{`{"ID":"uppercase"}`, `{"id":"folders"}`, `{"id":null}`} {
		if checkedFilePath("POST", "/api/saved-sql", []byte(body)) != "" {
			t.Fatal("invalid conditional save target")
		}
	}
}
