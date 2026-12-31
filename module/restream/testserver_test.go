package restream

import (
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/im-pingo/liveforge/module/rtmp"
)

// mockRTMPServer is a minimal RTMP ingest server for restream tests. It
// completes the handshake, answers connect/createStream/publish, and records
// the stream names clients publish.
type mockRTMPServer struct {
	ln   net.Listener
	addr string

	mu      sync.Mutex
	conns   int
	apps    []string
	streams []string
}

func startMockRTMP(t *testing.T) *mockRTMPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	s := &mockRTMPServer{ln: ln, addr: ln.Addr().String()}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns++
			s.mu.Unlock()
			go s.handle(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *mockRTMPServer) published() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.streams...)
}

func (s *mockRTMPServer) connectedApps() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.apps...)
}

func (s *mockRTMPServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

func (s *mockRTMPServer) handle(conn net.Conn) {
	defer conn.Close()

	const handshakeSize = 1536
	c0c1 := make([]byte, 1+handshakeSize)
	if _, err := io.ReadFull(conn, c0c1); err != nil {
		return
	}
	s0s1s2 := make([]byte, 1+handshakeSize+handshakeSize)
	s0s1s2[0] = 3
	if _, err := conn.Write(s0s1s2); err != nil {
		return
	}
	c2 := make([]byte, handshakeSize)
	if _, err := io.ReadFull(conn, c2); err != nil {
		return
	}

	cr := rtmp.NewChunkReader(conn, rtmp.DefaultChunkSize)
	cw := rtmp.NewChunkWriter(conn, 4096)
	for {
		msg, err := cr.ReadMessage()
		if err != nil {
			return
		}
		switch msg.TypeID {
		case rtmp.MsgSetChunkSize:
			if len(msg.Payload) >= 4 {
				cr.SetChunkSize(int(binary.BigEndian.Uint32(msg.Payload)))
			}
		case rtmp.MsgAMF0Command:
			vals, err := rtmp.AMF0Decode(msg.Payload)
			if err != nil || len(vals) < 2 {
				continue
			}
			cmd, _ := vals[0].(string)
			txnID, _ := vals[1].(float64)
			switch cmd {
			case "connect":
				if props, ok := vals[2].(map[string]any); ok {
					if app, ok := props["app"].(string); ok {
						s.mu.Lock()
						s.apps = append(s.apps, app)
						s.mu.Unlock()
					}
				}
				wack := make([]byte, 4)
				binary.BigEndian.PutUint32(wack, 2500000)
				_ = cw.WriteMessage(2, &rtmp.Message{
					TypeID: rtmp.MsgWindowAckSize, Length: 4, Payload: wack,
				})
				resp, _ := rtmp.AMF0Encode("_result", txnID,
					map[string]any{"fmsVer": "FMS/3,0,1,123", "capabilities": float64(31)},
					map[string]any{"level": "status", "code": "NetConnection.Connect.Success"},
				)
				_ = cw.WriteMessage(3, &rtmp.Message{
					TypeID: rtmp.MsgAMF0Command, Length: uint32(len(resp)), Payload: resp, // #nosec G115 -- test RTMP responses are small.
				})
			case "createStream":
				resp, _ := rtmp.AMF0Encode("_result", txnID, nil, float64(1))
				_ = cw.WriteMessage(3, &rtmp.Message{
					TypeID: rtmp.MsgAMF0Command, Length: uint32(len(resp)), Payload: resp, // #nosec G115 -- test RTMP responses are small.
				})
			case "publish":
				name, _ := vals[3].(string)
				s.mu.Lock()
				s.streams = append(s.streams, name)
				s.mu.Unlock()
				resp, _ := rtmp.AMF0Encode("onStatus", float64(0), nil,
					map[string]any{"level": "status", "code": "NetStream.Publish.Start"},
				)
				_ = cw.WriteMessage(5, &rtmp.Message{
					TypeID: rtmp.MsgAMF0Command, Length: uint32(len(resp)), StreamID: 1, Payload: resp, // #nosec G115 -- test RTMP responses are small.
				})
			}
		}
	}
}
