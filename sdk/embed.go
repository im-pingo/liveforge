// Package sdk embeds the browser SDK bundles served by LiveForge under /sdk/.
package sdk

import _ "embed"

// PlayerJS is the official liveforge-player.js bundle.
//
//go:embed liveforge-player.js
var PlayerJS []byte

// ClientJS is the LiveForge REST, webhook, and WHIP helper bundle.
//
//go:embed liveforge.js
var ClientJS []byte
