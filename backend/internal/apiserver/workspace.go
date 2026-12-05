package apiserver

import (
	"io/fs"
	"net/http"
)

// WithWorkspace serves the browser client from the API origin. Only the public
// entry point and built assets are exposed from the supplied directory.
func WithWorkspace(api http.Handler, files fs.FS) http.Handler {
	router := http.NewServeMux()
	for path, name := range map[string]string{
		"/{$}": "index.html", "/workspace/styles.css": "styles.css",
		"/workspace/coast.webp": "coast.webp",
		"/workspace/app.js":     "dist/app.js", "/workspace/protocol.js": "dist/protocol.js",
		"/workspace/auth.js":                 "dist/auth.js",
		"/workspace/upload.js":               "dist/upload.js",
		"/workspace/transcript.js":           "dist/transcript.js",
		"/workspace/frame-analysis.js":       "dist/frame-analysis.js",
		"/workspace/chat.js":                 "dist/chat.js",
		"/workspace/note-editor.js":          "dist/note-editor.js",
		"/workspace/collection-workspace.js": "dist/collection-workspace.js",
		"/workspace/task-center.js":          "dist/task-center.js",
		"/workspace/evaluation.js":           "dist/evaluation.js",
	} {
		router.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
			http.ServeFileFS(w, r, files, name)
		})
	}
	router.Handle("/", api)
	return router
}
