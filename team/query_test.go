package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestQueryPolicyDoesNotFollowRetargetedSource(t *testing.T) {
	s, dir := setup(t)
	path := filepath.Join(dir, "sources")
	v := querySource{Name: "fixture", Host: "mysql", Port: "3306", Database: "sample",
		Username: "dbx_reader", Password: pass, PrivateNetwork: true}
	write := func(source querySource) {
		b, _ := json.Marshal(querySources{"fixture": source})
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(v)
	if err := s.loadQuery(path); err != nil {
		t.Fatal(err)
	}
	user := s.users["admin"]
	admin := signIn(t, s, user.Name, pass)
	expect(t, req(s, "PATCH", "/api/team/query/grants",
		`{"user_id":"`+user.ID+`","connection_id":"fixture","enabled":true}`, domain, admin), 200)
	v.Password = "rotated-test-password"
	write(v)
	if err := s.loadQuery(path); err != nil || len(s.queryList(user, false)) != 1 {
		t.Fatal("rotating the same principal's password should preserve grants")
	}
	v.Database = "another"
	write(v)
	if err := s.loadQuery(path); err != nil || len(s.queryList(user, false)) != 0 {
		t.Fatal("retargeting a source must discard the previous grant")
	}
	v.Database = "wide_scope"
	write(v)
	if err := s.loadQuery(path); err == nil {
		t.Fatal("database grant wildcard accepted")
	}
}
