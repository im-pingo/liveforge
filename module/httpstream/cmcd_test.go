package httpstream

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func setupCMCDStream(t *testing.T) (*Module, string) {
	t.Helper()
	m, srv, addr := newHTTPTestServer(t)
	stream, err := srv.StreamHub().GetOrCreate("live/cmcd")
	if err != nil {
		t.Fatal(err)
	}
	pub := &mediaPublisher{info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	hlsMgr := m.getOrCreateHLS("live/cmcd", stream)
	hlsMgr.mu.Lock()
	hlsMgr.segments = append(hlsMgr.segments, &HLSSegment{SeqNum: 0, Duration: 2.0, Data: []byte("seg-data")})
	hlsMgr.nextSeqNum = 1
	hlsMgr.mu.Unlock()
	return m, addr
}

func TestHandlerRecordsCMCDQueryAndHeaders(t *testing.T) {
	m, addr := setupCMCDStream(t)
	client := &http.Client{Timeout: 2 * time.Second}

	query := url.Values{}
	query.Set("CMCD", `sid="q1",sf=h,bl=4000,mtp=2000,bs`)
	resp, err := client.Get(addr + "/live/cmcd.m3u8?" + query.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query cmcd status = %d", resp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, addr+"/live/cmcd.m3u8", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("CMCD-Object", `sid="h1",sf=h,bl=2500`)
	req.Header.Set("CMCD-Request", `mtp=1500`)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("header cmcd status = %d", resp.StatusCode)
	}

	summary := m.server.QoE().Summary()
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/cmcd" {
		t.Fatalf("summary = %+v", summary)
	}
	item := summary.Streams[0]
	if item.CMCDReports != 2 || item.Sessions != 2 {
		t.Fatalf("cmcd reports = %d sessions = %d, want 2/2", item.CMCDReports, item.Sessions)
	}
	if item.StallCount != 1 {
		t.Fatalf("stall count = %d, want 1 (bs flag)", item.StallCount)
	}
	if item.BufferMsAvg != 3250 {
		t.Fatalf("buffer avg = %v, want (4000+2500)/2 = 3250", item.BufferMsAvg)
	}
	if item.ThroughputKbpsAvg != 1750 {
		t.Fatalf("throughput avg = %v, want (2000+1500)/2 = 1750", item.ThroughputKbpsAvg)
	}
}

func TestHandlerIgnoresRequestWithoutCMCD(t *testing.T) {
	m, addr := setupCMCDStream(t)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(addr + "/live/cmcd.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if summary := m.server.QoE().Summary(); summary.TotalReports != 0 || len(summary.Streams) != 0 {
		t.Fatalf("plain request must not create QoE entries: %+v", summary)
	}
}
