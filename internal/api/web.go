package api

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	indexFile = "index.html"
	assets    = "assets/" // file names there contain a hash of the content
)

// webApp serves the interface. Any path that is not a file belongs to the app's own router.
func webApp(files fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, notFound("dlish has no such address."))
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		content, err := fs.ReadFile(files, name)
		if err != nil {
			if strings.HasPrefix(name, assets) { // a page from before an update, asking for old files
				writeError(w, notFound("dlish was updated. Reload the page."))
				return
			}
			name = indexFile
			if content, err = fs.ReadFile(files, name); err != nil {
				writeError(w, err)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		if strings.HasPrefix(name, assets) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		// Minimal installations may have no MIME database.
		if name == "manifest.webmanifest" {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
	})
}
