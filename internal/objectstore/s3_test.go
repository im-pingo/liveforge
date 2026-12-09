package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

type fakeS3Object struct {
	data        []byte
	contentType string
	modTime     time.Time
}

// fakeS3 implements the path-style subset of S3 the store uses. Requests are
// unsigned from the client's perspective; the fake ignores signatures.
type fakeS3Request struct {
	method string
	path   string
	query  string
	header http.Header
}

type fakeS3 struct {
	mu       sync.Mutex
	bucket   string
	objects  map[string]fakeS3Object
	requests []fakeS3Request
}

func newFakeS3(t *testing.T, bucket string) (*fakeS3, *httptest.Server) {
	t.Helper()
	fake := &fakeS3{bucket: bucket, objects: make(map[string]fakeS3Object)}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, server
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	bucket, objectKey, hasObject := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	f.mu.Lock()
	f.requests = append(f.requests, fakeS3Request{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
	f.mu.Unlock()
	if bucket != f.bucket {
		http.Error(w, "no such bucket", http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if !hasObject || objectKey == "" {
			http.Error(w, "invalid key", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		f.mu.Lock()
		f.objects[objectKey] = fakeS3Object{
			data:        body,
			contentType: r.Header.Get("Content-Type"),
			modTime:     time.Now().UTC(),
		}
		f.mu.Unlock()
		w.Header().Set("ETag", `"etag"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodHead:
		f.mu.Lock()
		object, ok := f.objects[objectKey]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(object.data)))
		w.Header().Set("Content-Type", object.contentType)
		w.Header().Set("Last-Modified", object.modTime.Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if hasObject && objectKey != "" {
			f.mu.Lock()
			object, ok := f.objects[objectKey]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", object.contentType)
			http.ServeContent(w, r, objectKey, object.modTime, bytes.NewReader(object.data))
			return
		}
		f.list(w, r)
	case http.MethodDelete:
		f.mu.Lock()
		delete(f.objects, objectKey)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unsupported", http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) list(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	type content struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	}
	type result struct {
		XMLName     xml.Name  `xml:"ListBucketResult"`
		Xmlns       string    `xml:"xmlns,attr"`
		Name        string    `xml:"Name"`
		Prefix      string    `xml:"Prefix"`
		KeyCount    int       `xml:"KeyCount"`
		MaxKeys     int       `xml:"MaxKeys"`
		IsTruncated bool      `xml:"IsTruncated"`
		Contents    []content `xml:"Contents"`
	}
	f.mu.Lock()
	keys := make([]string, 0, len(f.objects))
	for key := range f.objects {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	payload := result{
		Xmlns:    "http://s3.amazonaws.com/doc/2006-03-01/",
		Name:     f.bucket,
		Prefix:   prefix,
		KeyCount: len(keys),
		MaxKeys:  1000,
	}
	for _, key := range keys {
		object := f.objects[key]
		payload.Contents = append(payload.Contents, content{
			Key:          key,
			Size:         int64(len(object.data)),
			LastModified: object.modTime.Format(time.RFC3339),
		})
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(payload)
}

func newTestS3Store(t *testing.T) (*S3Store, *fakeS3) {
	t.Helper()
	t.Setenv("LIVEFORGE_TEST_S3_ACCESS", "access")
	t.Setenv("LIVEFORGE_TEST_S3_SECRET", "secret")
	fake, server := newFakeS3(t, "test-bucket")
	store, err := NewS3Store(config.S3Config{
		Endpoint:     server.URL,
		Region:       "us-east-1",
		Bucket:       "test-bucket",
		Prefix:       "captures",
		AccessKeyEnv: "LIVEFORGE_TEST_S3_ACCESS",
		SecretKeyEnv: "LIVEFORGE_TEST_S3_SECRET",
		PathStyle:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, fake
}

func TestS3StoreRoundTrip(t *testing.T) {
	store, fake := newTestS3Store(t)
	ctx := context.Background()
	data := []byte("0123456789")

	if _, err := store.Put(ctx, "cap_a.jpg", bytes.NewReader(data), int64(len(data)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	stored, ok := fake.objects["captures/cap_a.jpg"]
	fake.mu.Unlock()
	if !ok || !bytes.Equal(stored.data, data) {
		t.Fatalf("uploaded object = %q, want %q", stored.data, data)
	}

	info, err := store.Stat(ctx, "cap_a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(data)) || info.ContentType != "image/jpeg" {
		t.Fatalf("stat = %+v", info)
	}

	reader, openInfo, err := store.Open(ctx, "cap_a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if openInfo.Size != int64(len(data)) {
		t.Fatalf("open info = %+v", openInfo)
	}
	if _, seekErr := reader.Seek(4, io.SeekStart); seekErr != nil {
		t.Fatal(seekErr)
	}
	buf := make([]byte, 3)
	if _, readErr := io.ReadFull(reader, buf); readErr != nil {
		t.Fatal(readErr)
	}
	if string(buf) != "456" {
		t.Fatalf("read at offset = %q", buf)
	}
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "789" {
		t.Fatalf("rest = %q, err = %v", rest, err)
	}
	if pos, seekErr := reader.Seek(-3, io.SeekEnd); seekErr != nil || pos != 7 {
		t.Fatalf("seek to end = %d, %v", pos, seekErr)
	}
	tail, err := io.ReadAll(reader)
	if err != nil || string(tail) != "789" {
		t.Fatalf("tail = %q, err = %v", tail, err)
	}

	items, err := store.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Key != "cap_a.jpg" {
		t.Fatalf("list = %+v", items)
	}

	if err := store.Delete(ctx, "cap_a.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(ctx, "cap_a.jpg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat after delete = %v, want ErrNotFound", err)
	}
}

func TestS3StoreSignsRequests(t *testing.T) {
	store, fake := newTestS3Store(t)
	data := []byte("signed payload")
	if _, err := store.Put(context.Background(), "cap_signed.jpg", bytes.NewReader(data), int64(len(data)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	var put *fakeS3Request
	for i := range fake.requests {
		if fake.requests[i].method == http.MethodPut {
			put = &fake.requests[i]
			break
		}
	}
	if put == nil {
		t.Fatal("no PUT request recorded")
	}
	auth := put.header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=access/") || !strings.Contains(auth, "/us-east-1/s3/aws4_request") {
		t.Fatalf("authorization = %q", auth)
	}
	if !strings.Contains(auth, "SignedHeaders=") || !strings.Contains(auth, "x-amz-content-sha256") {
		t.Fatalf("authorization lacks signed payload hash: %q", auth)
	}
	if got, want := put.header.Get("X-Amz-Content-Sha256"), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("payload hash = %q, want %q", got, want)
	}
	if got := put.header.Get("X-Amz-Date"); got == "" {
		t.Fatal("missing X-Amz-Date")
	}
}

func TestS3StoreRequiresCredentials(t *testing.T) {
	t.Setenv("LIVEFORGE_TEST_S3_ACCESS", "")
	t.Setenv("LIVEFORGE_TEST_S3_SECRET", "")
	_, err := NewS3Store(config.S3Config{
		Endpoint:     "http://127.0.0.1:1",
		Region:       "us-east-1",
		Bucket:       "test-bucket",
		AccessKeyEnv: "LIVEFORGE_TEST_S3_ACCESS",
		SecretKeyEnv: "LIVEFORGE_TEST_S3_SECRET",
		PathStyle:    true,
	})
	if err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("missing credentials error = %v", err)
	}
}
