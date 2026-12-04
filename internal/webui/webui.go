package webui

import (
	"embed"
	"net/http"
)

//go:embed assets/*
var assets embed.FS

func New(handler http.Handler) http.Handler {
	mux := http.NewServeMux()
	for route, name := range map[string]string{"/{$}": "index.html", "/remote.css": "remote.css", "/remote.js": "remote.js", "/icons.css": "icons.css"} {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "assets/"+name)
		})
	}
	mux.Handle("/", handler)
	return mux
}
