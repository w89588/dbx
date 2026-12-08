package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func localSQLRequest(s *service, method, suffix, body, version string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, domain+nativePrefix+"saved-sql"+suffix, strings.NewReader(body))
	r.Header.Set("Origin", domain)
	r.Header.Set("Content-Type", "application/json")
	if version == "*" {
		r.Header.Set("If-None-Match", "*")
	} else if version != "" {
		r.Header.Set("If-Match", version)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	out := httptest.NewRecorder()
	s.serveHTTP(out, r)
	return out
}

func TestLocalLibraryIsolationAndPersistence(t *testing.T) {
	s, dir := setup(t)
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "alice", "editor")
	create(t, s, admin, "bob", "editor")
	create(t, s, admin, "viewer", "viewer")
	a := signIn(t, s, "alice", pass)
	b := signIn(t, s, "bob", pass)
	v := signIn(t, s, "viewer", pass)
	body := `{"id":"fixture","name":"Test","sql":"SELECT 10"}`
	post := func(c *http.Cookie, record, version string, status int) {
		t.Helper()
		expect(t, localSQLRequest(s, "POST", "", record, version, c), status)
	}
	post(a, body, "", 428)
	post(v, body, "*", 403)
	post(a, body, "*", 200)
	post(a, body, "*", 412)
	for _, c := range []*http.Cookie{b, v, admin} {
		r := localSQLRequest(s, "GET", "/fixture", "", "", c)
		expect(t, r, 200)
		if strings.TrimSpace(r.Body.String()) != "null" || r.Header().Get("ETag") != "" {
			t.Fatal("record visible outside owner's space")
		}
	}
	r := localSQLRequest(s, "GET", "", "", "", a)
	expect(t, r, 200)
	if !strings.Contains(r.Body.String(), "fixture") || strings.Contains(r.Body.String(), "SELECT 10") {
		t.Fatal("list must contain only metadata")
	}
	r = localSQLRequest(s, "GET", "/fixture", "", "", a)
	expect(t, r, 200)
	tag := r.Header().Get("ETag")
	if !savedFileVersion.MatchString(tag) || !bytes.Contains(r.Body.Bytes(), []byte("SELECT 10")) {
		t.Fatal("detail or version missing")
	}
	post(b, strings.Replace(body, "SELECT 10", "SELECT 20", 1), "*", 200)
	post(b, body, tag, 412)
	post(a, strings.Replace(body, "SELECT 10", "SELECT 11", 1), tag, 200)
	expect(t, localSQLRequest(s, "DELETE", "/fixture", "", tag, a), 412)
	owner := s.users["alice"].ID
	path := filepath.Join(dir, "workspaces", owner, "saved-sql.json")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("missing owner storage", err)
	}
	s, err = openService(dir, domain, "")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, localSQLRequest(s, "GET", "/fixture", "", "", a), 401)
	a = signIn(t, s, "alice", pass)
	r = localSQLRequest(s, "GET", "/fixture", "", "", a)
	if r.Code != 200 || !strings.Contains(r.Body.String(), "SELECT 11") || r.Header().Get("ETag") == tag {
		t.Fatal("updated private record did not survive restart")
	}
	expect(t, localSQLRequest(s, "DELETE", "/fixture", "", r.Header().Get("ETag"), a), 200)
	post(a, body, "*", 200)
	post(a, body, tag, 412)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	post(a, body, "*", 500)
	if after, _ := os.ReadFile(path); string(after) != "{" {
		t.Fatal("overwrote unreadable library")
	}
}

func TestLocalLibraryPausedSaveDoesNotBlockOtherAccount(t *testing.T) {
	s, dir := setup(t)
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "alice", "editor")
	create(t, s, admin, "bob", "editor")
	a := signIn(t, s, "alice", pass)
	b := signIn(t, s, "bob", pass)
	owner := s.users["alice"]
	const body = `{"id":"fixture","name":"Fixture","sql":"SELECT 10"}`
	staged, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest("POST", domain+nativePrefix+"saved-sql", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("If-None-Match", "*")
		r.AddCookie(a)
		w := httptest.NewRecorder()
		s.localLibrary(w, r, owner, "/api/saved-sql", func(path string, data []byte) (string, error) {
			close(staged)
			<-resume
			return stageFile(path, data)
		})
		result <- w
	}()
	select {
	case <-staged:
	case <-time.After(3 * time.Second):
		t.Fatal("owner A never reached staging")
	}

	other := make(chan []*httptest.ResponseRecorder, 1)
	go func() {
		other <- []*httptest.ResponseRecorder{
			req(s, "GET", "/api/team/query/sources", "", "", b),
			localSQLRequest(s, "POST", "", body, "*", b),
			req(s, "PATCH", "/api/team/users", `{"username":"alice","enabled":false}`, domain, admin),
		}
	}()
	select {
	case results := <-other:
		for _, r := range results {
			expect(t, r, 200)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("paused save blocked another member or administrator")
	}
	close(resume)
	select {
	case r := <-result:
		expect(t, r, 401)
	case <-time.After(3 * time.Second):
		t.Fatal("revoked save did not return")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "workspaces", owner.ID))
	if err != nil || len(entries) != 0 {
		t.Fatal("revoked save published data or left a temporary file", err)
	}
}
