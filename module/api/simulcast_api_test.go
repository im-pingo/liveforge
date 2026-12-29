package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestStreamDetailIncludesSimulcastLayers(t *testing.T) {
	h, s := newTestHandlers(t)
	stream, err := s.StreamHub().GetOrCreate("live/layers")
	if err != nil {
		t.Fatal(err)
	}
	pub := &testPublisher{id: "pub-layers", info: &avframe.MediaInfo{VideoCodec: avframe.CodecVP8, AudioCodec: avframe.CodecOpus}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}

	// Without simulcast the field is omitted.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/streams/live/layers", nil)
	w := httptest.NewRecorder()
	h.handleStreamDetail(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("detail status = %d", w.Code)
	}
	var info StreamInfo
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.SimulcastLayers) != 0 {
		t.Fatalf("SimulcastLayers = %v before attach, want empty", info.SimulcastLayers)
	}

	family, err := stream.AttachSimulcast(pub, []config.LayerConfig{
		{RID: "l", MaxBitrate: 1_000_000},
		{RID: "h", MaxBitrate: 3_000_000},
		{RID: "m", MaxBitrate: 2_000_000},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := family.LayerRIDs(); len(got) != 3 || got[0] != "h" || got[1] != "m" || got[2] != "l" {
		t.Fatalf("LayerRIDs = %v, want [h m l]", got)
	}
	// LayerRIDs returns a copy so callers cannot mutate the family ordering.
	rids := family.LayerRIDs()
	rids[0] = "mutated"
	if family.LayerRIDs()[0] != "h" {
		t.Fatal("LayerRIDs exposed internal slice")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/streams/live/layers", nil)
	w = httptest.NewRecorder()
	h.handleStreamDetail(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("detail status = %d", w.Code)
	}
	info = StreamInfo{}
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.SimulcastLayers) != 3 || info.SimulcastLayers[0] != "h" || info.SimulcastLayers[1] != "m" || info.SimulcastLayers[2] != "l" {
		t.Fatalf("SimulcastLayers = %v, want [h m l]", info.SimulcastLayers)
	}
}
