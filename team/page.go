package main

import (
	"bytes"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

//go:embed index.html
var page []byte

//go:embed app.js
var browserScript []byte

type workbenchAssets struct {
	html, js, css []byte
}

func loadWorkbench(dir string) (*workbenchAssets, error) {
	if dir == "" {
		return nil, nil
	}
	read := func(name string, max int64) ([]byte, error) {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > max {
			return nil, errors.New("missing or invalid team workbench bundle")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, errors.New("cannot open team workbench bundle")
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, max+1))
		if err != nil || int64(len(data)) != info.Size() {
			return nil, errors.New("cannot read team workbench bundle")
		}
		return data, nil
	}
	js, err := read("workbench.js", 1<<20)
	if err != nil {
		return nil, err
	}
	css, err := read("workbench.css", 128<<10)
	if err != nil {
		return nil, err
	}
	html := bytes.Replace(page, []byte("<!--team-workbench-assets-->"), []byte(`<link rel="stylesheet" href="/team-assets/workbench.css"><script src="/team-assets/workbench.js" defer></script>`), 1)
	return &workbenchAssets{html: html, js: js, css: css}, nil
}

func (assets *workbenchAssets) serveAsset(w http.ResponseWriter, r *http.Request) bool {
	if assets == nil || r.Method != http.MethodGet || r.URL.RawPath != "" || r.URL.RawQuery != "" {
		return false
	}
	switch r.URL.Path {
	case "/team-assets/workbench.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(assets.js)
	case "/team-assets/workbench.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(assets.css)
	default:
		return false
	}
	return true
}

func (assets *workbenchAssets) servePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	csp := "default-src 'none'; script-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"
	body := page
	if assets != nil {
		csp += "; style-src 'self'; img-src data:"
		body = assets.html
	}
	w.Header().Set("Content-Security-Policy", csp)
	_, _ = w.Write(body)
}
