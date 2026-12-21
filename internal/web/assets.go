package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"
)

// assetHashes are the static files' content hashes, by path (static/app.css).
// Pages link them with the hash, so a new version's page never gets an old
// version's file from the browser's cache.
var assetHashes = func() map[string]string {
	out := map[string]string{}
	err := fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:6])
		return nil
	})
	if err != nil {
		panic(err) // the files are embedded
	}
	return out
}()

// asset is the address of a static file for templates: {{asset "app.css"}}.
func asset(name string) string {
	return "/static/" + name + "?v=" + assetHashes["static/"+name]
}

// staticFiles serves the static files. One asked for by its current hash may
// be kept for good; others are checked with the server each time.
func staticFiles() http.Handler {
	files := http.FileServerFS(staticFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hash, ok := assetHashes[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			w.Header().Set("ETag", `"`+hash+`"`)
			if r.URL.Query().Get("v") == hash {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
		}
		files.ServeHTTP(w, r)
	})
}
