package admin

import (
	"embed"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
)

// The pin picker uses MapLibre GL JS from npm, pinned to NavigaTUM's version.
// Run `npm ci` in this directory before building.
//
//go:embed node_modules/maplibre-gl/package.json node_modules/maplibre-gl/LICENSE.txt node_modules/maplibre-gl/dist/maplibre-gl.mjs node_modules/maplibre-gl/dist/maplibre-gl-worker.mjs node_modules/maplibre-gl/dist/maplibre-gl.css
var mapLibreFiles embed.FS

// The names match dist/, because maplibre-gl.mjs loads the worker from its own directory.
var mapLibreAssets = map[string]string{
	"maplibre-gl.mjs":        "node_modules/maplibre-gl/dist/maplibre-gl.mjs",
	"maplibre-gl-worker.mjs": "node_modules/maplibre-gl/dist/maplibre-gl-worker.mjs",
	"maplibre-gl.css":        "node_modules/maplibre-gl/dist/maplibre-gl.css",
	"LICENSE.txt":            "node_modules/maplibre-gl/LICENSE.txt",
}

// mapLibrePath contains the version, so the files can be cached as immutable.
var mapLibrePath = func() string {
	raw, err := mapLibreFiles.ReadFile("node_modules/maplibre-gl/package.json")
	if err != nil {
		panic(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil || pkg.Version == "" {
		panic(fmt.Sprintf("read the maplibre-gl version: %v", err))
	}
	return "/third_party/maplibre-gl-" + pkg.Version + "/"
}()

// The worker runs under the CSP of its own response, so it needs eventMapCSP too.
func (s *server) serveMapLibre(w http.ResponseWriter, r *http.Request) {
	name, ok := mapLibreAssets[r.PathValue("file")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := mapLibreFiles.ReadFile(name)
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Security-Policy", eventMapCSP)
	_, _ = w.Write(body)
}
