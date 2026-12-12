// Package web serves the embedded, pre-built frontend with an SPA fallback.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// dist is populated by `npm run build` in server/web (vite outDir points here).
// In a fresh checkout it only holds .gitkeep; the placeholder below is served
// instead so the binary still builds and runs without Node.
//
//go:embed all:dist
var dist embed.FS

//go:embed placeholder.html
var placeholder []byte

// setHTMLHeaders adds the document security headers. Public share pages
// stay framable by design (wallboard embeds); everything else (login,
// dashboard, settings) refuses framing. The policy is strict because the
// app is fully same-origin: no external scripts, styles, fonts or
// connections at runtime.
func setHTMLHeaders(w http.ResponseWriter, p string) {
	frame := "'self'"
	if strings.HasPrefix(p, "/share/") {
		frame = "*"
	} else {
		w.Header().Set("X-Frame-Options", "DENY")
	}
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; base-uri 'self'; form-action 'self'; object-src 'none'; "+
			"script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data: blob:; font-src 'self' data:; "+
			"connect-src 'self'; worker-src 'self' blob:; "+
			"frame-ancestors "+frame)
}

// Handler serves static assets; unknown paths fall back to index.html so the
// client-side router can handle them.
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	files := http.FS(sub)
	server := http.FileServer(files)
	_, indexErr := sub.Open("index.html")
	built := indexErr == nil
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)
		if p != "/" {
			if f, err := files.Open(p); err == nil {
				f.Close()
				if strings.HasPrefix(p, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				server.ServeHTTP(w, r)
				return
			}
		}
		// A missing build asset must not fall back to index.html: serving HTML
		// where JS/CSS was requested fails later and far less obviously (e.g.
		// MapLibre's worker dying on a wrong-MIME module script).
		if strings.HasPrefix(p, "/assets/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		setHTMLHeaders(w, p)
		if !built {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(placeholder)
			return
		}
		r.URL.Path = "/"
		server.ServeHTTP(w, r)
	})
}
