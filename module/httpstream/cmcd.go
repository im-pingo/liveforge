package httpstream

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/im-pingo/liveforge/pkg/cmcd"
)

// recordCMCD folds CMCD (CTA-5004) request metadata into the server QoE
// store. Players that enable CMCD (hls.js cmcd config, or any player adding
// the CMCD query parameter or headers) contribute buffer, throughput, and
// starvation samples without sending JSON beacons. Requests without CMCD and
// rejected CMCD payloads are ignored.
func (m *Module) recordCMCD(r *http.Request, streamKey string) {
	data, ok := cmcd.ParseRequest(r)
	if !ok {
		return
	}
	if err := m.server.QoE().RecordCMCD(streamKey, data, time.Now()); err != nil {
		slog.Debug("cmcd report rejected", "module", "httpstream", "stream", streamKey, "error", err)
	}
}
