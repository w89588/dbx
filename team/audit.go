package main

import "net/http"

// Record metadata only. Do not add URL query strings, request bodies,
// database endpoints, SQL, result data or cookies to this sink.
func (s *service) recordAudit(r *http.Request, actor, subject, action, outcome string) {
	if s.audit != nil {
		s.audit.InfoContext(r.Context(), "dbx_team_audit", "actor_id", actor,
			"subject_id", subject, "action", action, "outcome", outcome)
	}
}
