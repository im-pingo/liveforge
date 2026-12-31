# Demo site

A static local demo page that drives the official browser player
(`/sdk/liveforge-player.js`) against a LiveForge server running on this
machine. It is not a hosted demo: there is no public URL, no backend, and no
build step. LiveForge does not operate a hosted demo instance or a managed
cloud service (see [docs/editions.md](../../docs/editions.md)).

The page is a reference for embedding the player in your own site: it loads
`hls.min.js`, `mpegts.min.js`, and `liveforge-player.js` from the management
listener's `/sdk/` allowlist and calls `LiveForgePlayer.create` with
`streamKey`, `httpBase`, `webrtcBase`, and an optional viewer token.

## Run it

1. Start LiveForge with the sample local development configuration and publish
   a stream to `live/demo`:

   ```sh
   ./liveforge -c configs/liveforge.yaml
   ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
     -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
     -c:a aac -f flv rtmp://localhost:1935/live/demo
   ```

   `configs/liveforge.yaml` is for local development only (no auth or TLS,
   `admin/admin` console); do not expose it publicly.

2. Serve this directory with any static file server:

   ```sh
   python3 -m http.server 8000 -d examples/demo-site
   ```

3. Open `http://localhost:8000/` in a browser. The page starts playing
   `live/demo` with the default bases.

## Query parameters

The page prefills the form from the query string; the form fields override the
defaults before you press Play.

| Parameter | Default | Meaning |
| --- | --- | --- |
| `stream` | `live/demo` | Stream key to play |
| `apiBase` | `http://127.0.0.1:8090` | Management API base that serves `/sdk/` |
| `httpBase` | `http://127.0.0.1:8080` | HTTP media base for HLS and HTTP-FLV |
| `webrtcBase` | `http://127.0.0.1:8443` | WebRTC media base for WHEP |
| `token` | empty | Viewer token added to WHEP, HLS, and FLV requests |

Example:

```text
http://localhost:8000/?stream=live/demo&apiBase=http://127.0.0.1:8090&token=<viewer-token>
```

The page leaves QoE beacons off (`qoe: false`) because it is served from a
different origin; the built-in `/watch/{stream_key}` page reports QoE and is
the recommended shareable page. Viewer tokens are short-lived credentials:
query strings appear in browser history and proxy logs.

## Checks

The static page is checked by the repository contract tests:

```sh
CGO_ENABLED=0 go test ./config -run TestDemoSiteContract -count=1
```

The test verifies that the page loads the three `/sdk/` bundles from the
management listener, creates the player with `httpBase` and `webrtcBase`, and
references only loopback URLs.

## Related

- [Showcase: reference patterns](../../docs/showcase.md)
- [Watch, embed, player, and SDKs](../../docs/recipes/watch-embed-player.md)
- [Five-minute quickstart](../../docs/quickstart.md)
