package core

import (
	"sync"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type usageRecord struct {
	kind      string
	streamKey string
	id        string
	protocol  string
	delta     int
}

type recordingUsageObserver struct {
	mu      sync.Mutex
	records []usageRecord
}

func (o *recordingUsageObserver) PublisherAttached(streamKey string, pub Publisher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.records = append(o.records, usageRecord{kind: "attach", streamKey: streamKey, id: pub.ID()})
}

func (o *recordingUsageObserver) PublisherDetached(streamKey string, pub Publisher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.records = append(o.records, usageRecord{kind: "detach", streamKey: streamKey, id: pub.ID()})
}

func (o *recordingUsageObserver) SubscribersChanged(streamKey, protocol string, delta int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.records = append(o.records, usageRecord{kind: "subscribers", streamKey: streamKey, protocol: protocol, delta: delta})
}

func (o *recordingUsageObserver) snapshot() []usageRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]usageRecord(nil), o.records...)
}

type relayTestPublisher struct {
	testPublisher
}

func (*relayTestPublisher) ClusterRelay() bool { return true }

func TestStreamHubUsageObserverReportsPublishersAndSubscribers(t *testing.T) {
	hub := NewStreamHub(newTestStreamConfig(), config.LimitsConfig{}, NewEventBus())
	observer := &recordingUsageObserver{}
	early, err := hub.GetOrCreate("live/early")
	if err != nil {
		t.Fatal(err)
	}
	// Streams created before the observer is installed still report usage.
	hub.SetUsageObserver(observer)

	pub := &testPublisher{id: "pub-1", info: &avframe.MediaInfo{}}
	if err = early.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	snapshot := early.StartupSnapshot()
	release, err := early.AddSubscriberForGeneration("rtmp", snapshot.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := early.AddSubscriber("hls"); err != nil {
		t.Fatal(err)
	}
	early.RemoveSubscriber("hls")
	early.RemoveSubscriber("hls") // no-op: nothing left to remove
	release()
	release() // idempotent release reports nothing
	if !early.RemovePublisherIf(pub) {
		t.Fatal("RemovePublisherIf did not detach the active publisher")
	}
	early.RemovePublisherIf(pub) // already detached: no report

	want := []usageRecord{
		{kind: "attach", streamKey: "live/early", id: "pub-1"},
		{kind: "subscribers", streamKey: "live/early", protocol: "rtmp", delta: 1},
		{kind: "subscribers", streamKey: "live/early", protocol: "hls", delta: 1},
		{kind: "subscribers", streamKey: "live/early", protocol: "hls", delta: -1},
		{kind: "subscribers", streamKey: "live/early", protocol: "rtmp", delta: -1},
		{kind: "detach", streamKey: "live/early", id: "pub-1"},
	}
	assertUsageRecords(t, observer.snapshot(), want)
}

func TestStreamHubUsageObserverReportsCloseAndRemoval(t *testing.T) {
	hub := NewStreamHub(newTestStreamConfig(), config.LimitsConfig{}, NewEventBus())
	observer := &recordingUsageObserver{}
	hub.SetUsageObserver(observer)

	stream, err := hub.GetOrCreate("live/close")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-close", info: &avframe.MediaInfo{}}); err != nil {
		t.Fatal(err)
	}
	hub.Remove("live/close")
	stream.Close() // already destroying: no second detach

	assertUsageRecords(t, observer.snapshot(), []usageRecord{
		{kind: "attach", streamKey: "live/close", id: "pub-close"},
		{kind: "detach", streamKey: "live/close", id: "pub-close"},
	})
}

func TestStreamUsageObserverIgnoresPrivateStreamsAndRemoval(t *testing.T) {
	hub := NewStreamHub(newTestStreamConfig(), config.LimitsConfig{}, NewEventBus())
	observer := &recordingUsageObserver{}
	hub.SetUsageObserver(observer)

	// A stream built outside the hub, such as a simulcast layer, has no
	// observer and never reports usage.
	private := NewStream("live/private", newTestStreamConfig(), config.LimitsConfig{}, nil)
	if err := private.SetPublisher(&testPublisher{id: "private", info: &avframe.MediaInfo{}}); err != nil {
		t.Fatal(err)
	}
	if err := private.AddSubscriber("rtmp"); err != nil {
		t.Fatal(err)
	}
	if got := observer.snapshot(); len(got) != 0 {
		t.Fatalf("private stream reported usage: %+v", got)
	}

	hub.SetUsageObserver(nil)
	stream, err := hub.GetOrCreate("live/after")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "after", info: &avframe.MediaInfo{}}); err != nil {
		t.Fatal(err)
	}
	if got := observer.snapshot(); len(got) != 0 {
		t.Fatalf("removed observer still received usage: %+v", got)
	}
}

func TestRelaySubscriberProtocol(t *testing.T) {
	label := RelaySubscriberProtocol("rtp")
	if label != "cluster-rtp" || !IsRelaySubscriberProtocol(label) {
		t.Fatalf("relay label = %q", label)
	}
	for _, viewer := range []string{"rtmp", "rtp", "gb28181", "http-flv", ""} {
		if IsRelaySubscriberProtocol(viewer) {
			t.Fatalf("viewer protocol %q reported as a relay leg", viewer)
		}
	}
}

func TestIsRelayPublisher(t *testing.T) {
	if IsRelayPublisher(&testPublisher{id: "plain"}) {
		t.Fatal("plain publisher reported as a cluster relay")
	}
	if !IsRelayPublisher(&relayTestPublisher{testPublisher: testPublisher{id: "relay"}}) {
		t.Fatal("relay publisher was not recognized")
	}
}

func assertUsageRecords(t *testing.T, got, want []usageRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("usage records = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("usage record %d = %+v, want %+v (all: %+v)", i, got[i], want[i], got)
		}
	}
}

func TestStreamHubAddsMultipleUsageObservers(t *testing.T) {
	hub := NewStreamHub(newTestStreamConfig(), config.LimitsConfig{}, NewEventBus())
	first := &recordingUsageObserver{}
	second := &recordingUsageObserver{}
	removeFirst := hub.AddUsageObserver(first)
	hub.AddUsageObserver(second)

	stream, err := hub.GetOrCreate("live/multi")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&testPublisher{id: "pub-m", info: &avframe.MediaInfo{}}); err != nil {
		t.Fatal(err)
	}
	want := []usageRecord{{kind: "attach", streamKey: "live/multi", id: "pub-m"}}
	assertUsageRecords(t, first.snapshot(), want)
	assertUsageRecords(t, second.snapshot(), want)

	removeFirst()
	removeFirst() // idempotent
	if err := stream.AddSubscriber("rtmp"); err != nil {
		t.Fatal(err)
	}
	assertUsageRecords(t, first.snapshot(), want)
	assertUsageRecords(t, second.snapshot(), []usageRecord{
		{kind: "attach", streamKey: "live/multi", id: "pub-m"},
		{kind: "subscribers", streamKey: "live/multi", protocol: "rtmp", delta: 1},
	})
}

func TestStreamHubSetUsageObserverReplacesAddedObservers(t *testing.T) {
	hub := NewStreamHub(newTestStreamConfig(), config.LimitsConfig{}, NewEventBus())
	added := &recordingUsageObserver{}
	hub.AddUsageObserver(added)
	primary := &recordingUsageObserver{}
	hub.SetUsageObserver(primary)

	stream, err := hub.GetOrCreate("live/replace")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.AddSubscriber("rtmp"); err != nil {
		t.Fatal(err)
	}
	if got := added.snapshot(); len(got) != 0 {
		t.Fatalf("replaced observer still received records: %+v", got)
	}
	assertUsageRecords(t, primary.snapshot(), []usageRecord{
		{kind: "subscribers", streamKey: "live/replace", protocol: "rtmp", delta: 1},
	})
}
