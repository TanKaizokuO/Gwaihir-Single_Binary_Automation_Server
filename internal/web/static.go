package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

//go:embed static
var staticFiles embed.FS

// asset is one file, compressed once at start.
type asset struct {
	kind      string
	raw, gzip []byte
}

type assets struct {
	byName map[string]string // "style.css" -> "/static/style.0a1b2c3d.css"
	byURL  map[string]*asset
}

var assetKinds = map[string]string{
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json",
}

// loadAssets gives every file in static/ a name that changes with its content,
// so browsers can keep it for a year.
func loadAssets() *assets {
	a := &assets{byName: map[string]string{}, byURL: map[string]*asset{}}
	err := fs.WalkDir(staticFiles, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := staticFiles.ReadFile(p)
		if err != nil {
			return err
		}
		ext := path.Ext(p)
		kind, known := assetKinds[ext]
		if !known {
			return nil
		}
		name := strings.TrimPrefix(p, "static/")
		if name == "speculation.json" {
			kind = "application/speculationrules+json"
		}
		sum := sha256.Sum256(raw)
		url := "/static/" + strings.TrimSuffix(name, ext) + "." + hex.EncodeToString(sum[:4]) + ext
		var z bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
		zw.Write(raw)
		zw.Close()
		a.byName[name] = url
		a.byURL[url] = &asset{kind: kind, raw: raw, gzip: z.Bytes()}
		return nil
	})
	if err != nil {
		panic(err) // the files are built in, so this is a bug
	}
	return a
}

// url returns the address of a file in static/.
func (a *assets) url(name string) string {
	u, ok := a.byName[name]
	if !ok {
		panic("web: no static file " + name)
	}
	return u
}

func (a *assets) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	f, ok := a.byURL[r.URL.Path]
	if !ok || r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	h.Set("Content-Type", f.kind)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")
	body := f.raw
	if acceptsGzip(r) && len(f.gzip) < len(f.raw) {
		h.Set("Content-Encoding", "gzip")
		body = f.gzip
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodGet {
		w.Write(body)
	}
}

func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.TrimSpace(name) == "gzip" {
			q = strings.ReplaceAll(q, " ", "")
			return q != "q=0" && q != "q=0.0"
		}
	}
	return false
}
