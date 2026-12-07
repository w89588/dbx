package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const domain = "https://team.example.test"
const pass = "different-test-only-passphrase"

func setup(t *testing.T) (*service, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "bootstrap")
	if err := os.WriteFile(file, []byte(pass+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openService(dir, domain, file)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}
func req(s *service, method, path, body, origin string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, domain+path, bytes.NewBufferString(body))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.serveHTTP(w, r)
	return w
}
func expect(t *testing.T, r *httptest.ResponseRecorder, code int) {
	t.Helper()
	if r.Code != code {
		t.Fatalf("want %d got %d: %s", code, r.Code, r.Body.String())
	}
}
func signIn(t *testing.T, s *service, name, pw string) *http.Cookie {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"username": name, "password": pw})
	r := req(s, "POST", "/api/team/login", string(b), domain, nil)
	expect(t, r, 200)
	cs := r.Result().Cookies()
	if len(cs) != 1 || !cs[0].Secure || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("bad cookie")
	}
	return cs[0]
}
func create(t *testing.T, s *service, adm *http.Cookie, name, role string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"username": name, "password": pass, "role": role})
	expect(t, req(s, "POST", "/api/team/users", string(b), domain, adm), 201)
}
func TestDefaultDenialAndIsolation(t *testing.T) {
	s, dir := setup(t)
	expect(t, req(s, "GET", "/api/team/workspace", "", "", nil), 401)
	admin := signIn(t, s, "ADMIN", pass)
	create(t, s, admin, "alice", "editor")
	create(t, s, admin, "bob", "editor")
	create(t, s, admin, "reader", "viewer")
	alice := signIn(t, s, "alice", pass)
	bob := signIn(t, s, "bob", pass)
	reader := signIn(t, s, "reader", pass)
	path := "/api/team/workspace"
	expect(t, req(s, "PUT", path, `{"draft_sql":"alice private"}`, domain, alice), 200)
	expect(t, req(s, "PUT", path, `{"draft_sql":"bob private"}`, domain, bob), 200)
	expect(t, req(s, "PUT", path, `{"draft_sql":"denied"}`, domain, reader), 403)
	expect(t, req(s, "GET", "/api/team/users", "", "", alice), 403)
	expect(t, req(s, "PATCH", "/api/team/users", `{"username":"alice","role":"admin"}`, domain, alice), 403)
	expect(t, req(s, "PUT", path, `{"draft_sql":"x"}`, "https://other.test", alice), 403)
	expect(t, req(s, "PUT", path, `{"draft_sql":"x","owner":"bob"}`, domain, alice), 400)
	expect(t, req(s, "POST", "/api/query/execute", "{}", domain, admin), 404)
	expect(t, req(s, "GET", "/api/team/me", "", "", alice), 200)
	for i, c := range []*http.Cookie{alice, bob, admin} {
		w := req(s, "GET", path+"?owner=alice", "", "", c)
		expect(t, w, 200)
		list := []string{`{"draft_sql":"alice private"}`, `{"draft_sql":"bob private"}`, `{"draft_sql":""}`}
		if w.Body.String() != list[i]+"\n" {
			t.Fatalf("wrong workspace %d", i)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "workspaces"))
	if err != nil || len(entries) != 2 {
		t.Fatal("workspaces not separate")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "accounts.json")); err != nil || bytes.Contains(data, []byte(pass)) {
		t.Fatal("stored plaintext credential")
	}
	restarted, err := openService(dir, domain, "missing-file-is-ignored")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, req(restarted, "GET", path, "", "", alice), 401)
	alice2 := signIn(t, restarted, "alice", pass)
	if r := req(restarted, "GET", path, "", "", alice2); r.Code != 200 || !bytes.Contains(r.Body.Bytes(), []byte("alice private")) {
		t.Fatal("lost Alice workspace", r.Code)
	}
}
func TestRevocationAndLastAdmin(t *testing.T) {
	s, _ := setup(t)
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "other", "admin")
	other := signIn(t, s, "other", pass)
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i, c := range []*http.Cookie{admin, other} {
		wg.Add(1)
		go func(i int, c *http.Cookie) {
			defer wg.Done()
			target := []string{"other", "admin"}[i]
			b, _ := json.Marshal(map[string]any{"username": target, "enabled": false})
			codes <- req(s, "PATCH", "/api/team/users", string(b), domain, c).Code
		}(i, c)
	}
	wg.Wait()
	close(codes)
	success := 0
	for v := range codes {
		if v == 200 {
			success++
		} else if v != 401 && v != 409 {
			t.Fatal(v)
		}
	}
	if success != 1 {
		t.Fatal("admin invariant")
	}
	for _, name := range []string{"admin", "other"} {
		if !s.users[name].Enabled {
			continue
		}
		adm := signIn(t, s, name, pass)
		expect(t, req(s, "PATCH", "/api/team/users", `{"username":"`+name+`","enabled":false}`, domain, adm), 409)
		expect(t, req(s, "POST", "/api/team/password", `{"old_password":"wrong","new_password":"new passphrase 2026"}`, domain, adm), 403)
		expect(t, req(s, "POST", "/api/team/password", `{"old_password":"`+pass+`","new_password":"new passphrase 2026"}`, domain, adm), 200)
		expect(t, req(s, "GET", "/api/team/me", "", "", adm), 401)
		signIn(t, s, name, "new passphrase 2026")
	}
}
func TestMissingBootstrapAndInsecureOrigin(t *testing.T) {
	if _, err := openService(t.TempDir(), domain, ""); err == nil {
		t.Fatal("boot without password")
	}
	if _, err := openService(t.TempDir(), "http://team.example.test", ""); err == nil {
		t.Fatal("insecure upstream accepted")
	}
}

func TestBrowserContextRejectsWritesFromThePreviousLogin(t *testing.T) {
	s, _ := setup(t)
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "alice", "editor")
	create(t, s, admin, "bob", "editor")
	first, second := signIn(t, s, "alice", pass), signIn(t, s, "bob", pass)
	call := func(method, path, body string, cookie *http.Cookie, context string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, domain+"/api/team/"+path, bytes.NewBufferString(body))
		r.AddCookie(cookie)
		r.Header.Set("Origin", domain)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-DBX-Team-Context", context)
		w := httptest.NewRecorder()
		s.serveHTTP(w, r)
		return w
	}
	marker := func(c *http.Cookie) string {
		r := call("GET", "me", "", c, "")
		expect(t, r, 200)
		var info map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		v, _ := info["workspace_context"].(string)
		if !idValid(v, 32) || v == c.Value {
			t.Fatal("expected a separate non-credential browser context")
		}
		return v
	}
	old, current := marker(first), marker(second)
	if old == current {
		t.Fatal("session contexts must differ")
	}
	expect(t, call("PUT", "workspace", `{"draft_sql":"alice-only"}`, first, old), 200)
	for _, path := range []string{"workspace", "native/history", "query/run", "logout"} {
		r := call("POST", path, "{}", second, old)
		expect(t, r, 409)
		if r.Body.String() != "{\"error\":\"workspace_session_changed\"}\n" {
			t.Fatal(r.Body.String())
		}
	}
	expect(t, call("PUT", "workspace", `{"draft_sql":"stale-alice"}`, second, old), 409)
	r := call("GET", "workspace", "", second, current)
	expect(t, r, 200)
	if r.Body.String() != "{\"draft_sql\":\"\"}\n" {
		t.Fatal("stale request wrote to Bob's workspace")
	}
	newAlice := signIn(t, s, "alice", pass)
	expect(t, call("GET", "workspace", "", newAlice, old), 409)
}
