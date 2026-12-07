package rtspwire

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReadHeadLeavesBodyUnread(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("ANNOUNCE rtsp://localhost/live RTSP/1.0\r\nCSeq: 7\r\nContent-Length: 4\r\n\r\nbody"))
	start, headers, err := ReadHead(reader)
	if err != nil {
		t.Fatal(err)
	}
	if start != "ANNOUNCE rtsp://localhost/live RTSP/1.0" || headers.Get("CSeq") != "7" {
		t.Fatalf("unexpected head %q, %#v", start, headers)
	}
	body, err := ReadBody(reader, headers)
	if err != nil || string(body) != "body" {
		t.Fatalf("body = %q, %v", body, err)
	}
}

func TestReadHeadRejectsMalformedAndOversizedHeaders(t *testing.T) {
	cases := map[string]string{
		"oversized start line":      strings.Repeat("A", maxLineBytes) + "\n\n",
		"oversized header line":     "OPTIONS x RTSP/1.0\r\nX-Long: " + strings.Repeat("a", maxLineBytes) + "\r\n\r\n",
		"oversized section":         "OPTIONS x RTSP/1.0\r\n" + strings.Repeat("X-Fill: "+strings.Repeat("a", 4000)+"\r\n", 17) + "\r\n",
		"invalid header field name": "OPTIONS x RTSP/1.0\r\nBad Key: value\r\n\r\n",
		"invalid value":             "OPTIONS x RTSP/1.0\r\nX-Test: bad\x01value\r\n\r\n",
		"missing colon":             "OPTIONS x RTSP/1.0\r\nX-Test\r\n\r\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := ReadHead(bufio.NewReader(strings.NewReader(input))); err == nil {
				t.Fatal("invalid RTSP head accepted")
			}
		})
	}
}

func TestReadBodyRejectsAmbiguousLengthBeforeReading(t *testing.T) {
	cases := []http.Header{
		{"Transfer-Encoding": {"chunked"}},
		{"Content-Length": {"1", "1"}},
		{"Content-Length": {""}},
		{"Content-Length": {"-1"}},
		{"Content-Length": {"1.5"}},
		{"Content-Length": {"1048577"}},
	}
	for _, headers := range cases {
		probe := &readProbe{}
		reader := bufio.NewReader(probe)
		if _, err := ReadBody(reader, headers); err == nil {
			t.Fatalf("invalid RTSP body framing accepted: %#v", headers)
		}
		if probe.calls != 0 {
			t.Fatalf("invalid framing read body %d times: %#v", probe.calls, headers)
		}
	}
}

func TestReadBodyZeroAndTruncated(t *testing.T) {
	for _, headers := range []http.Header{nil, {"Content-Length": {"0"}}} {
		body, err := ReadBody(bufio.NewReader(failOnRead{}), headers)
		if err != nil || body != nil {
			t.Fatalf("zero body = %v, %v", body, err)
		}
	}
	if _, err := ReadBody(bufio.NewReader(strings.NewReader("short")), http.Header{"Content-Length": {"6"}}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated body error = %v", err)
	}
}

type failOnRead struct{}

func (failOnRead) Read([]byte) (int, error) { return 0, errors.New("body was read") }

type readProbe struct{ calls int }

func (p *readProbe) Read([]byte) (int, error) { p.calls++; return 0, errors.New("body was read") }
