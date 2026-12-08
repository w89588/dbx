package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	localLibraryBytes = 2 << 20
	localLibraryCount = 128
)

type localSQL struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SQL          string `json:"sql"`
	ConnectionID string `json:"connectionId"`
	Database     string `json:"database"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

type localSQLEntry struct {
	File     localSQL `json:"file"`
	Revision string   `json:"revision"`
}

func readLocalLibrary(path string) (map[string]localSQLEntry, error) {
	rows := make(map[string]localSQLEntry)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, localLibraryBytes+1))
	if err != nil || len(data) > localLibraryBytes || json.Unmarshal(data, &rows) != nil ||
		rows == nil || len(rows) > localLibraryCount {
		return nil, errors.New("invalid private SQL library")
	}
	for id, entry := range rows {
		if id != entry.File.ID || !validLocalSQL(entry.File) || !idValid(entry.Revision, 32) {
			return nil, errors.New("invalid private SQL library entry")
		}
	}
	return rows, nil
}

func validLocalSQL(file localSQL) bool {
	return nativeID.MatchString(file.ID) && file.ID != "folders" &&
		strings.TrimSpace(file.Name) != "" && utf8.RuneCountInString(file.Name) <= 120 &&
		len(file.SQL) <= 32768 && strings.TrimSpace(file.SQL) != "" &&
		file.ConnectionID == "" && file.Database == ""
}

func (s *service) librarySession(r *http.Request, u account) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, valid := s.current(r)
	return valid && current == u
}

func (s *service) localLibrary(w http.ResponseWriter, r *http.Request, u account, route string, stage func(string, []byte) (string, error)) {
	var file localSQL
	if r.Method == "POST" {
		if !decode(w, r, &file, 128<<10) {
			return
		}
		file.Name = strings.TrimSpace(file.Name)
		if !validLocalSQL(file) {
			failure(w, 400, "invalid_input")
			return
		}
	}
	id := strings.TrimPrefix(route, savedFilePrefix)
	if r.Method == "POST" {
		id = file.ID
	}
	match, absent := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
	if r.Method != "GET" {
		switch {
		case match == "" && absent == "":
			failure(w, 428, "saved_sql_version_required")
			return
		case match == "" && absent == "*" && r.Method == "POST":
		case absent == "" && savedFileVersion.MatchString(match):
		default:
			failure(w, 400, "invalid_input")
			return
		}
	}

	// Serialize compare-and-save only for this owner. Readers use the
	// immutable snapshot published by rename and never see staged data.
	if r.Method != "GET" {
		value, _ := s.libraryLocks.LoadOrStore(u.ID, &sync.Mutex{})
		ownerLock := value.(*sync.Mutex)
		ownerLock.Lock()
		defer ownerLock.Unlock()
	}
	if !s.librarySession(r, u) {
		failure(w, 401, "login_required")
		return
	}
	root := filepath.Join(s.dir, "workspaces", u.ID)
	path := filepath.Join(root, "saved-sql.json")
	rows, err := readLocalLibrary(path)
	if err != nil {
		failure(w, 500, "workspace_unavailable")
		return
	}
	entry, exists := rows[id]
	if r.Method == "GET" {
		if !s.librarySession(r, u) {
			failure(w, 401, "login_required")
			return
		}
		if route == "/api/saved-sql" {
			type summary struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			list := make([]summary, 0, len(rows))
			for _, item := range rows {
				list = append(list, summary{item.File.ID, item.File.Name})
			}
			response(w, 200, map[string]any{"files": list, "folders": []any{}})
		} else if !exists {
			response(w, 200, nil)
		} else {
			w.Header().Set("ETag", fileETag([]byte(entry.Revision)))
			response(w, 200, entry.File)
		}
		s.recordAudit(r, u.ID, u.ID, "local.saved_sql.read", "success")
		return
	}

	if (absent == "*" && exists) || (match != "" && (!exists || match != fileETag([]byte(entry.Revision)))) {
		failure(w, 412, "saved_sql_changed")
		return
	}
	action := "local.saved_sql.save"
	if r.Method == "DELETE" {
		delete(rows, id)
		action = "local.saved_sql.delete"
	} else {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		file.CreatedAt, file.UpdatedAt = now, now
		if exists {
			file.CreatedAt = entry.File.CreatedAt
		}
		rows[id] = localSQLEntry{File: file, Revision: randomHex(32)}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		failure(w, 500, "persist_failed")
		return
	}
	if len(rows) > localLibraryCount || len(data) > localLibraryBytes {
		failure(w, 413, "saved_sql_library_full")
		return
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		failure(w, 500, "persist_failed")
		return
	}
	tmp, err := stage(path, data)
	if err != nil {
		failure(w, 500, "persist_failed")
		return
	}
	defer os.Remove(tmp)

	// The final publish and session check are ordered against account
	// changes. Reading, encoding, writing, fsync and responses stay outside
	// the account lock, so an unrelated user does not wait on those steps.
	s.mu.Lock()
	current, valid := s.current(r)
	if valid && current == u {
		err = os.Rename(tmp, path)
	}
	s.mu.Unlock()
	if !valid || current != u {
		failure(w, 401, "login_required")
		return
	}
	if err != nil {
		failure(w, 500, "persist_failed")
		return
	}
	s.recordAudit(r, u.ID, u.ID, action, "success")
	response(w, 200, map[string]bool{"ok": true})
}
