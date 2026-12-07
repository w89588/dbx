package main

import (
	_ "embed"
	"net/http"
)

//go:embed index.html
var page []byte

//go:embed app.js
var browserScript []byte

func servePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	_, _ = w.Write(page)
}
