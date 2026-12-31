package api

import (
	"io/fs"
	"net/http"
	"strings"
	"sync"

	"github.com/im-pingo/liveforge/sdk"
)

type sdkAsset struct {
	data        []byte
	contentType string
}

var (
	sdkAssetsOnce sync.Once
	sdkAssets     map[string]sdkAsset
)

// loadSDKAssets exposes the official SDK bundles next to the vendored hls.js
// and mpegts.js builds already embedded for the console, so watch and embed
// pages can load everything from the same origin.
func loadSDKAssets() map[string]sdkAsset {
	sdkAssetsOnce.Do(func() {
		assets := map[string]sdkAsset{
			"liveforge-player.js": {data: sdk.PlayerJS, contentType: "text/javascript; charset=utf-8"},
			"liveforge.js":        {data: sdk.ClientJS, contentType: "text/javascript; charset=utf-8"},
		}
		for _, name := range []string{"hls.min.js", "mpegts.min.js"} {
			if data, err := fs.ReadFile(staticFS, "static/"+name); err == nil {
				assets[name] = sdkAsset{data: data, contentType: "text/javascript; charset=utf-8"}
			}
		}
		sdkAssets = assets
	})
	return sdkAssets
}

// sdkHandler serves /sdk/<name> for a fixed allowlist of embedded bundles.
func sdkHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/sdk/")
		asset, ok := loadSDKAssets()[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", asset.contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(asset.data)
	})
}
