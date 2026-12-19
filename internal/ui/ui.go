// Package ui is a thin web page over the intent API: create intents, follow
// their status, change, retry and delete them. It is static files embedded
// in trellis-api and served from the same address, so it needs no build
// step, no extra program and no CORS. Every action is a call to /v1; the
// page holds no rules of its own.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var files embed.FS

// Handler serves the page under /ui/.
func Handler() http.Handler {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // the embedded tree is fixed at build time
	}
	fileServer := http.StripPrefix("/ui/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The page changes with each release; never serve a stale copy.
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	})
}
