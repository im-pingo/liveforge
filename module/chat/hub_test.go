package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func newTestClient(key string) *client {
	ctx, cancel := context.WithCancel(context.Background())
	return &client{id: newID(clientIDPrefix), name: "tester", key: key, send: make(chan []byte, clientQueueDepth), ctx: ctx, cancel: cancel}
}

func noWelcome(roomView) []byte { return nil }

func TestHubJoinQueuesWelcomeFirst(t *testing.T) {
	h := newHub()
	now := time.Unix(1000, 0)
	if _, err := h.appendMessage(Message{ID: "msg_1", StreamKey: "live/a", Kind: KindChat, Text: "first"}, 10, 10, now); err != nil {
		t.Fatal(err)
	}
	c := newTestClient("live/a")
	if _, err := h.join("live/a", c, 10, 10, 10, now, func(view roomView) []byte {
		data, _ := json.Marshal(map[string]any{"type": "welcome", "history": view.Messages, "viewers": view.Viewers})
		return data
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-c.send:
		var event struct {
			Type    string    `json:"type"`
			History []Message `json:"history"`
			Viewers int       `json:"viewers"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type != "welcome" || len(event.History) != 1 || event.History[0].Text != "first" || event.Viewers != 1 {
			t.Fatalf("welcome = %+v", event)
		}
	default:
		t.Fatal("welcome was not queued")
	}
}

func TestHubRoomCapacityAndEviction(t *testing.T) {
	h := newHub()
	now := time.Unix(1000, 0)
	busy := newTestClient("live/busy")
	if _, err := h.join("live/busy", busy, 2, 1, 10, now, noWelcome); err != nil {
		t.Fatal(err)
	}
	if _, err := h.join("live/busy", newTestClient("live/busy"), 2, 1, 10, now, noWelcome); !errors.Is(err, errRoomFull) {
		t.Fatalf("second join err = %v, want errRoomFull", err)
	}
	if _, err := h.appendMessage(Message{ID: "msg_idle", StreamKey: "live/idle", Text: "x"}, 10, 2, now); err != nil {
		t.Fatal(err)
	}
	// The idle room has no clients, so a third stream evicts it and its index.
	if _, err := h.appendMessage(Message{ID: "msg_new", StreamKey: "live/new", Text: "y"}, 10, 2, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.view("live/idle", 10); ok {
		t.Fatal("idle room was not evicted")
	}
	if _, _, ok := h.deleteMessage("msg_idle"); ok {
		t.Fatal("evicted message is still indexed")
	}
	// Both remaining rooms are protected or newest; with every room holding a
	// client, a new stream is rejected.
	other := newTestClient("live/new")
	if _, err := h.join("live/new", other, 2, 5, 10, now, noWelcome); err != nil {
		t.Fatal(err)
	}
	if _, err := h.appendMessage(Message{ID: "msg_x", StreamKey: "live/x", Text: "z"}, 10, 2, now); !errors.Is(err, errTooManyStreams) {
		t.Fatalf("append err = %v, want errTooManyStreams", err)
	}
}

func TestHubHistoryTrimAndDelete(t *testing.T) {
	h := newHub()
	now := time.Unix(1000, 0)
	for i, id := range []string{"msg_1", "msg_2", "msg_3"} {
		if _, err := h.appendMessage(Message{ID: id, StreamKey: "live/a", Text: id}, 2, 10, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	view, ok := h.view("live/a", 10)
	if !ok || len(view.Messages) != 2 || view.Messages[0].ID != "msg_2" || view.Messages[1].ID != "msg_3" {
		t.Fatalf("view = %+v", view)
	}
	if _, _, ok = h.deleteMessage("msg_1"); ok {
		t.Fatal("trimmed message is still indexed")
	}
	key, _, ok := h.deleteMessage("msg_2")
	if !ok || key != "live/a" {
		t.Fatalf("delete = %q, %v", key, ok)
	}
	view, _ = h.view("live/a", 10)
	if len(view.Messages) != 1 || view.Messages[0].ID != "msg_3" {
		t.Fatalf("view after delete = %+v", view)
	}
	if view, _ := h.view("live/a", 1); len(view.Messages) != 1 {
		t.Fatalf("limited view = %+v", view)
	}
}

func TestHubProductAndLikes(t *testing.T) {
	h := newHub()
	now := time.Unix(1000, 0)
	if _, cleared, err := h.setProduct("live/a", nil, 10, now); err != nil || cleared {
		t.Fatalf("clear without room = %v, %v", cleared, err)
	}
	c := newTestClient("live/a")
	r, err := h.join("live/a", c, 10, 10, 10, now, noWelcome)
	if err != nil {
		t.Fatal(err)
	}
	if _, pinned, err := h.setProduct("live/a", &Product{Title: "Lamp"}, 10, now); err != nil || !pinned {
		t.Fatalf("pin = %v, %v", pinned, err)
	}
	view, _ := h.view("live/a", 10)
	if view.Product == nil || view.Product.Title != "Lamp" {
		t.Fatalf("product = %+v", view.Product)
	}
	h.addLikes(r, 3, now)
	h.addLikes(r, 2, now)
	updates := h.flushLikes()
	if len(updates) != 1 || updates[0].total != 5 || len(updates[0].clients) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	if again := h.flushLikes(); len(again) != 0 {
		t.Fatalf("likes flushed twice: %+v", again)
	}
	if _, cleared, err := h.setProduct("live/a", nil, 10, now); err != nil || !cleared {
		t.Fatalf("clear = %v, %v", cleared, err)
	}
	rooms, clients := h.stats()
	if rooms != 1 || clients != 1 {
		t.Fatalf("stats = %d, %d", rooms, clients)
	}
	h.leave(r, c, now)
	if all := h.close(); len(all) != 0 {
		t.Fatalf("close returned %d clients after leave", len(all))
	}
	if _, err := h.appendMessage(Message{ID: "msg_z", StreamKey: "live/a"}, 10, 10, now); !errors.Is(err, errHubClosed) {
		t.Fatalf("append after close err = %v", err)
	}
}
