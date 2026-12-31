package chat

import (
	"encoding/json"
	"errors"
	"sync"
	"time"
)

var (
	errTooManyStreams = errors.New("chat stream capacity reached")
	errRoomFull       = errors.New("chat room is full")
	errHubClosed      = errors.New("chat is shutting down")
)

// room is one stream's chat state. All fields are guarded by hub.mu.
type room struct {
	key        string
	clients    map[*client]struct{}
	history    []Message
	product    *Product
	likes      uint64
	likesDirty bool
	lastActive time.Time
}

// hub owns every room behind one mutex. Operations are bounded by
// history_size, max_streams, and max_clients_per_stream, so holding the lock
// while copying state stays cheap.
type hub struct {
	mu     sync.Mutex
	rooms  map[string]*room
	index  map[string]string // message ID -> stream key
	closed bool
}

// roomView is the read-only snapshot returned by the management API.
type roomView struct {
	StreamKey string    `json:"stream_key"`
	Viewers   int       `json:"viewers"`
	Likes     uint64    `json:"likes"`
	Product   *Product  `json:"product"`
	Messages  []Message `json:"messages"`
}

// likeUpdate carries one coalesced like total to a room's clients.
type likeUpdate struct {
	key     string
	total   uint64
	clients []*client
}

func newHub() *hub {
	return &hub{rooms: make(map[string]*room), index: make(map[string]string)}
}

// roomLocked returns the room for key, creating it when absent. When the hub
// is at maxStreams it evicts the least recently active room without clients;
// it fails when every room has connected clients.
func (h *hub) roomLocked(key string, maxStreams int, now time.Time) (*room, error) {
	if r, ok := h.rooms[key]; ok {
		return r, nil
	}
	if maxStreams > 0 && len(h.rooms) >= maxStreams {
		var victim *room
		for _, candidate := range h.rooms {
			if len(candidate.clients) > 0 {
				continue
			}
			if victim == nil || candidate.lastActive.Before(victim.lastActive) {
				victim = candidate
			}
		}
		if victim == nil {
			return nil, errTooManyStreams
		}
		h.dropRoomLocked(victim)
	}
	r := &room{key: key, clients: make(map[*client]struct{}), lastActive: now}
	h.rooms[key] = r
	return r, nil
}

func (h *hub) dropRoomLocked(r *room) {
	for _, msg := range r.history {
		delete(h.index, msg.ID)
	}
	delete(h.rooms, r.key)
}

// join registers c in the room for key and queues the welcome frame built by
// welcome before any later broadcast can reach the client.
func (h *hub) join(key string, c *client, maxStreams, maxClients, historyLimit int, now time.Time, welcome func(roomView) []byte) (*room, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errHubClosed
	}
	r, err := h.roomLocked(key, maxStreams, now)
	if err != nil {
		return nil, err
	}
	if maxClients > 0 && len(r.clients) >= maxClients {
		return nil, errRoomFull
	}
	r.clients[c] = struct{}{}
	r.lastActive = now
	if payload := welcome(h.viewLocked(r, historyLimit)); payload != nil {
		c.send <- payload
	}
	return r, nil
}

func (h *hub) leave(r *room, c *client, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(r.clients, c)
	r.lastActive = now
}

// appendMessage stores msg in its room, trims history to historySize, and
// returns the clients that should receive it.
func (h *hub) appendMessage(msg Message, historySize, maxStreams int, now time.Time) ([]*client, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errHubClosed
	}
	r, err := h.roomLocked(msg.StreamKey, maxStreams, now)
	if err != nil {
		return nil, err
	}
	r.history = append(r.history, msg)
	h.index[msg.ID] = msg.StreamKey
	if historySize < 1 {
		historySize = 1
	}
	if excess := len(r.history) - historySize; excess > 0 {
		for _, old := range r.history[:excess] {
			delete(h.index, old.ID)
		}
		r.history = append([]Message(nil), r.history[excess:]...)
	}
	r.lastActive = now
	return clientsLocked(r), nil
}

// deleteMessage removes one message by ID and returns its stream key and the
// clients to notify.
func (h *hub) deleteMessage(id string) (string, []*client, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key, ok := h.index[id]
	if !ok {
		return "", nil, false
	}
	delete(h.index, id)
	r, ok := h.rooms[key]
	if !ok {
		return "", nil, false
	}
	for i, msg := range r.history {
		if msg.ID == id {
			r.history = append(r.history[:i:i], r.history[i+1:]...)
			break
		}
	}
	return key, clientsLocked(r), true
}

// setProduct pins (product != nil) or clears (product == nil) the product card
// for key. Clearing a stream without a room is a no-op that reports false.
func (h *hub) setProduct(key string, product *Product, maxStreams int, now time.Time) ([]*client, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, false, errHubClosed
	}
	if product == nil {
		r, ok := h.rooms[key]
		if !ok || r.product == nil {
			return nil, false, nil
		}
		r.product = nil
		r.lastActive = now
		return clientsLocked(r), true, nil
	}
	r, err := h.roomLocked(key, maxStreams, now)
	if err != nil {
		return nil, false, err
	}
	copied := *product
	r.product = &copied
	r.lastActive = now
	return clientsLocked(r), true, nil
}

func (h *hub) addLikes(r *room, count uint64, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r.likes += count
	r.likesDirty = true
	r.lastActive = now
}

// flushLikes returns one coalesced update per room whose like total changed.
func (h *hub) flushLikes() []likeUpdate {
	h.mu.Lock()
	defer h.mu.Unlock()
	var updates []likeUpdate
	for key, r := range h.rooms {
		if !r.likesDirty {
			continue
		}
		r.likesDirty = false
		if len(r.clients) == 0 {
			continue
		}
		updates = append(updates, likeUpdate{key: key, total: r.likes, clients: clientsLocked(r)})
	}
	return updates
}

// view returns a snapshot of key's room; ok is false when no room exists.
func (h *hub) view(key string, limit int) (roomView, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.rooms[key]
	if !ok {
		return roomView{StreamKey: key, Messages: []Message{}}, false
	}
	return h.viewLocked(r, limit), true
}

func (h *hub) viewLocked(r *room, limit int) roomView {
	history := r.history
	if limit > 0 && len(history) > limit {
		history = history[len(history)-limit:]
	}
	view := roomView{
		StreamKey: r.key,
		Viewers:   len(r.clients),
		Likes:     r.likes,
		Messages:  append([]Message{}, history...),
	}
	if r.product != nil {
		copied := *r.product
		view.Product = &copied
	}
	return view
}

func (h *hub) stats() (rooms, clients int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rooms {
		clients += len(r.clients)
	}
	return len(h.rooms), clients
}

// close stops admission and returns every connected client.
func (h *hub) close() []*client {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	total := 0
	for _, r := range h.rooms {
		total += len(r.clients)
	}
	all := make([]*client, 0, total)
	for _, r := range h.rooms {
		all = append(all, clientsLocked(r)...)
	}
	return all
}

func clientsLocked(r *room) []*client {
	out := make([]*client, 0, len(r.clients))
	for c := range r.clients {
		out = append(out, c)
	}
	return out
}

func encodeEvent(event map[string]any) []byte {
	data, err := json.Marshal(event)
	if err != nil {
		return nil
	}
	return data
}
