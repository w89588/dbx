package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestAuditOnlyRecordsActionAndScope(t *testing.T) {
	s, _ := setup(t)
	var out bytes.Buffer
	s.audit = slog.New(slog.NewJSONHandler(&out, nil))
	admin := signIn(t, s, "admin", pass)
	create(t, s, admin, "alice", "editor")
	alice := signIn(t, s, "alice", pass)
	expect(t, req(s, "PATCH", "/api/team/users?secret=hidden-query", `{"password":"hidden-body"}`, domain, alice), 403)
	events := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events[event["action"].(string)] = event
	}
	created, denied := events["accounts.create"], events["accounts.manage"]
	if created["actor_id"] != s.users["admin"].ID || created["subject_id"] != s.users["alice"].ID ||
		denied["actor_id"] != s.users["alice"].ID || denied["outcome"] != "denied" {
		t.Fatal("unexpected audit identity or outcome")
	}
	for _, private := range []string{pass, "hidden-query", "hidden-body", admin.Value, alice.Value} {
		if strings.Contains(out.String(), private) {
			t.Fatal("audit output included private request data")
		}
	}
}
