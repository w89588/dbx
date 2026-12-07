package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type querySource struct {
	Name           string
	Host           string
	Port           string
	Database       string
	Username       string
	Password       string
	PrivateNetwork bool `json:"private_network"`
}

var mysqlIdentifier = regexp.MustCompile("^[A-Za-z0-9_]{1,64}$")

// MySQL database-level GRANT patterns may treat even quoted underscores
// as wildcards. This backend accepts only unambiguous database identifiers.
var mysqlDatabase = regexp.MustCompile("^[A-Za-z0-9]{1,64}$")
var mysqlAddress = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$")
var mysqlPort = regexp.MustCompile("^[0-9]{1,5}$")
var grantLine = regexp.MustCompile("^GRANT (USAGE ON [*][.][*]|SELECT ON `([A-Za-z0-9_]+)`[.][*]) TO `[A-Za-z0-9_]+`@`[A-Za-z0-9_.:%-]+`$")

type querySources map[string]querySource
type queryGrants map[string]map[string]string // stable user ID -> source ID -> source identity

func readQueryFile(path string, out any) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	const limit = 2 << 20
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || len(b) > limit {
		return errors.New("invalid query configuration")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("invalid query configuration")
	}
	return nil
}
func (s *service) loadQuery(sources string) error {
	if sources == "" {
		return nil
	}
	if readQueryFile(sources, &s.querySources) != nil || s.querySources == nil || len(s.querySources) > 64 {
		return errors.New("invalid MySQL source secret")
	}
	for key, v := range s.querySources {
		if !nativeID.MatchString(key) || !mysqlAddress.MatchString(v.Host) || !mysqlPort.MatchString(v.Port) ||
			!mysqlDatabase.MatchString(v.Database) || !mysqlIdentifier.MatchString(v.Username) ||
			strings.EqualFold(v.Username, "root") || !validPassword(v.Password) || strings.TrimSpace(v.Name) == "" || len(v.Name) > 128 {
			return errors.New("invalid MySQL source entry")
		}
		if _, e := net.LookupPort("tcp", v.Port); e != nil || v.Port == "0" {
			return errors.New("invalid MySQL source port")
		}
	}
	s.queryAccess = make(queryGrants)
	err := readQueryFile(filepath.Join(s.dir, "query-grants.json"), &s.queryAccess)
	if err != nil && !errors.Is(err, os.ErrNotExist) || s.queryAccess == nil {
		return errors.New("invalid persisted query grants")
	}
	s.querySlots = make(chan struct{}, 8)
	return nil
}
func (v querySource) binding() string {
	key, _ := json.Marshal([]any{strings.ToLower(v.Host), v.Port, v.Database, v.Username, v.PrivateNetwork})
	h := sha256.Sum256(key)
	return hex.EncodeToString(h[:])
}

type queryLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *service) queryList(u account, admin bool) []queryLabel {
	out := make([]queryLabel, 0, len(s.querySources))
	for id, v := range s.querySources {
		if admin || s.queryAccess[u.ID][id] == v.binding() {
			out = append(out, queryLabel{id, v.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func (s *service) queryAdmin(w http.ResponseWriter, r *http.Request, actor account) {
	if actor.Role != "admin" {
		failure(w, 403, "administrator_required")
		return
	}
	if r.Method == "GET" {
		grants := map[string][]string{}
		for _, u := range s.users {
			ids := []string{}
			for _, item := range s.queryList(u, false) {
				ids = append(ids, item.ID)
			}
			grants[u.ID] = ids
		}
		response(w, 200, map[string]any{"sources": s.queryList(actor, true), "grants": grants})
		return
	}
	var in struct {
		User    string `json:"user_id"`
		Source  string `json:"connection_id"`
		Enabled *bool  `json:"enabled"`
	}
	if !decode(w, r, &in, 4096) {
		return
	}
	v, ok := s.querySources[in.Source]
	found := false
	for _, u := range s.users {
		if u.ID == in.User {
			found = true
			break
		}
	}
	if !ok || !found || in.Enabled == nil {
		failure(w, 400, "invalid_grant")
		return
	}
	next := make(queryGrants, len(s.queryAccess))
	for id, entries := range s.queryAccess {
		copyEntries := make(map[string]string, len(entries))
		for key, value := range entries {
			copyEntries[key] = value
		}
		next[id] = copyEntries
	}
	if next[in.User] == nil {
		next[in.User] = map[string]string{}
	}
	if *in.Enabled {
		next[in.User][in.Source] = v.binding()
	} else {
		delete(next[in.User], in.Source)
	}
	if len(next[in.User]) == 0 {
		delete(next, in.User)
	}
	b, e := json.Marshal(next)
	if e != nil || atomicFile(filepath.Join(s.dir, "query-grants.json"), b) != nil {
		failure(w, 500, "persist_failed")
		return
	}
	s.queryAccess = next
	outcome := "revoked"
	if *in.Enabled {
		outcome = "granted"
	}
	s.recordQuery(r, actor.ID, in.User, in.Source, "query.grant", outcome)
	response(w, 200, map[string]bool{"ok": true})
}
func (s *service) recordQuery(r *http.Request, actor, subject, resource, action, outcome string) {
	if s.audit != nil {
		s.audit.InfoContext(r.Context(), "dbx_team_audit", "actor_id", actor, "subject_id", subject,
			"connection_id", resource, "action", action, "outcome", outcome)
	}
}

type selectInput struct {
	ConnectionID string `json:"connection_id"`
	SQL          string `json:"sql"`
}
type selectRows struct {
	Columns   []string    `json:"columns"`
	Rows      [][]*string `json:"rows"`
	Truncated bool        `json:"truncated"`
}

func (s *service) selectQuery(w http.ResponseWriter, r *http.Request, actor account) {
	var in selectInput
	if !decode(w, r, &in, 40<<10) {
		return
	}
	if !nativeID.MatchString(in.ConnectionID) || len(strings.TrimSpace(in.SQL)) == 0 || len(in.SQL) > 32<<10 {
		failure(w, 400, "invalid_input")
		return
	}
	v, ok := s.querySources[in.ConnectionID]
	permitted := func() bool {
		current, valid := s.current(r)
		return ok && valid && current == actor && s.queryAccess[actor.ID][in.ConnectionID] == v.binding()
	}
	s.mu.Lock()
	allowed := permitted()
	s.mu.Unlock()
	if !allowed {
		s.recordQuery(r, actor.ID, actor.ID, in.ConnectionID, "query.execute", "denied")
		failure(w, 403, "connection_not_granted")
		return
	}
	select {
	case s.querySlots <- struct{}{}:
		defer func() { <-s.querySlots }()
	default:
		failure(w, 429, "query_busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	value, e := runReadonly(ctx, v, in.SQL)
	s.mu.Lock()
	allowed = permitted()
	s.mu.Unlock()
	if !allowed {
		s.recordQuery(r, actor.ID, actor.ID, in.ConnectionID, "query.execute", "revoked")
		failure(w, 403, "connection_not_granted")
		return
	}
	if e != nil {
		s.recordQuery(r, actor.ID, actor.ID, in.ConnectionID, "query.execute", "rejected")
		failure(w, 422, "query_rejected")
		return
	}
	s.recordQuery(r, actor.ID, actor.ID, in.ConnectionID, "query.execute", "success")
	response(w, 200, value)
}
func runReadonly(ctx context.Context, v querySource, statement string) (out selectRows, err error) {
	config := mysql.NewConfig()
	config.Logger = log.New(io.Discard, "", 0) // Database/driver diagnostics are not safe audit fields.
	config.Net = "tcp"
	config.Addr = net.JoinHostPort(v.Host, v.Port)
	config.DBName = v.Database
	config.User = v.Username
	config.Passwd = v.Password
	config.TLSConfig = "true"
	if v.PrivateNetwork {
		config.TLSConfig = "false"
	}
	config.Timeout = 3 * time.Second
	config.ReadTimeout = 5 * time.Second
	config.WriteTimeout = 3 * time.Second
	connector, e := mysql.NewConnector(config)
	if e != nil {
		return out, e
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	defer db.Close()
	conn, e := db.Conn(ctx)
	if e != nil {
		return out, e
	}
	defer conn.Close()
	grants, e := conn.QueryContext(ctx, "SHOW GRANTS")
	if e != nil {
		return out, e
	}
	seenSelect := false
	for grants.Next() {
		var line string
		if e = grants.Scan(&line); e != nil {
			grants.Close()
			return out, e
		}
		m := grantLine.FindStringSubmatch(line)
		if m == nil || (m[2] != "" && m[2] != v.Database) {
			grants.Close()
			return out, errors.New("MySQL grants not confined to read-only database")
		}
		seenSelect = seenSelect || m[2] == v.Database
	}
	e = grants.Err()
	grants.Close()
	if e != nil || !seenSelect {
		return out, errors.New("no direct read-only grant")
	}
	tx, e := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return out, e
	}
	defer tx.Rollback()
	stmt, e := tx.PrepareContext(ctx, statement) // single prepared statement; driver multiStatements stays disabled
	if e != nil {
		return out, e
	}
	defer stmt.Close()
	rows, e := stmt.QueryContext(ctx)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	out.Columns, e = rows.Columns()
	if e != nil || len(out.Columns) == 0 || len(out.Columns) > 64 {
		return out, errors.New("expected bounded query result")
	}
	out.Rows = make([][]*string, 0)
	size := 0
	for rows.Next() {
		if len(out.Rows) == 200 {
			out.Truncated = true
			break
		}
		values := make([]*string, len(out.Columns))
		dest := make([]any, len(values))
		for i := range dest {
			dest[i] = &values[i]
		}
		if e = rows.Scan(dest...); e != nil {
			return out, e
		}
		for _, value := range values {
			if value != nil {
				size += len(*value)
			}
		}
		if size > 256<<10 {
			out.Truncated = true
			break
		}
		out.Rows = append(out.Rows, values)
	}
	return out, rows.Err()
}
