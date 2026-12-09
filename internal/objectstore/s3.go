package objectstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/im-pingo/liveforge/config"
)

const (
	s3ListLimit = 100000
	// emptyPayloadHash is the SHA-256 of an empty body, used for requests
	// without a payload.
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	s3RequestRetries = 3
)

// S3Store stores objects in an S3-compatible bucket. Keys are prefixed with
// the configured storage prefix.
//
// The client speaks the small S3 REST subset LiveForge needs (PUT/HEAD/GET/
// DELETE/ListObjectsV2) and signs each request with AWS Signature Version 4.
// It deliberately avoids the AWS service client modules so the binary does
// not link unused service code.
type S3Store struct {
	endpoint  url.URL
	bucket    string
	prefix    string
	region    string
	pathStyle bool
	creds     aws.Credentials
	signer    *v4.Signer
	client    *http.Client
}

// NewS3Store builds an S3 client from configuration. Credentials are read from
// the configured environment variables.
func NewS3Store(cfg config.S3Config) (*S3Store, error) {
	cfg = config.NormalizeS3Config(cfg)
	if err := config.ValidateS3Config(cfg); err != nil {
		return nil, err
	}
	accessKey := strings.TrimSpace(os.Getenv(cfg.AccessKeyEnv))
	secretKey := strings.TrimSpace(os.Getenv(cfg.SecretKeyEnv))
	if accessKey == "" || secretKey == "" {
		return nil, fmt.Errorf("s3 credentials: set %s and %s", cfg.AccessKeyEnv, cfg.SecretKeyEnv)
	}
	sessionToken := ""
	if cfg.SessionTokenEnv != "" {
		sessionToken = strings.TrimSpace(os.Getenv(cfg.SessionTokenEnv))
	}
	endpoint, err := s3Endpoint(cfg)
	if err != nil {
		return nil, err
	}
	return &S3Store{
		endpoint:  endpoint,
		bucket:    cfg.Bucket,
		prefix:    cfg.Prefix,
		region:    cfg.Region,
		pathStyle: cfg.PathStyle,
		creds: aws.Credentials{
			AccessKeyID:     accessKey,
			SecretAccessKey: secretKey,
			SessionToken:    sessionToken,
			Source:          "liveforge-env",
		},
		signer: v4.NewSigner(),
		client: &http.Client{},
	}, nil
}

func s3Endpoint(cfg config.S3Config) (url.URL, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	if !strings.Contains(endpoint, "://") {
		scheme := "https"
		if cfg.Insecure {
			scheme = "http"
		}
		endpoint = scheme + "://" + endpoint
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return url.URL{}, fmt.Errorf("s3 endpoint %q: %w", endpoint, err)
	}
	if parsed.Host == "" {
		return url.URL{}, fmt.Errorf("s3 endpoint %q: missing host", endpoint)
	}
	parsed.Path = ""
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return *parsed, nil
}

// Backend identifies the storage backend.
func (s *S3Store) Backend() string { return "s3" }

// Close releases idle HTTP connections.
func (s *S3Store) Close() error {
	s.client.CloseIdleConnections()
	return nil
}

func (s *S3Store) objectKey(key string) string {
	key = strings.TrimLeft(strings.TrimSpace(key), "/")
	if s.prefix == "" {
		return key
	}
	return s.prefix + "/" + key
}

func (s *S3Store) relativeKey(key string) string {
	key = strings.TrimLeft(key, "/")
	if s.prefix != "" && strings.HasPrefix(key, s.prefix+"/") {
		return strings.TrimPrefix(key, s.prefix+"/")
	}
	return key
}

func (s *S3Store) listPrefix(prefix string) string {
	prefix = strings.Trim(prefix, "/")
	switch {
	case s.prefix == "" && prefix == "":
		return ""
	case s.prefix == "":
		return prefix + "/"
	case prefix == "":
		return s.prefix + "/"
	default:
		return s.prefix + "/" + prefix
	}
}

// objectURL builds the request URL for one object. Path-style requests keep
// the bucket in the path; virtual-hosted-style requests put it in the host.
func (s *S3Store) objectURL(key string) url.URL {
	u := s.endpoint
	key = strings.TrimLeft(s.objectKey(key), "/")
	if s.pathStyle {
		u.Path = "/" + s.bucket + "/" + key
		return u
	}
	u.Host = s.bucket + "." + u.Host
	u.Path = "/" + key
	return u
}

// listURL builds the ListObjectsV2 request URL for one prefix.
func (s *S3Store) listURL(query url.Values) url.URL {
	u := s.endpoint
	if s.pathStyle {
		u.Path = "/" + s.bucket + "/"
	} else {
		u.Host = s.bucket + "." + u.Host
		u.Path = "/"
	}
	u.RawQuery = query.Encode()
	return u
}

// Put uploads one object. The reader must be seekable so uploads can be
// hashed, retried, and rewound.
func (s *S3Store) Put(ctx context.Context, key string, reader io.ReadSeeker, size int64, contentType string) (Info, error) {
	if size < 0 {
		return Info{}, fmt.Errorf("s3 put %s: size is required", key)
	}
	hash := sha256.New()
	read, err := io.Copy(hash, reader)
	if err != nil {
		return Info{}, fmt.Errorf("s3 put %s: hash: %w", key, err)
	}
	if read != size {
		return Info{}, fmt.Errorf("s3 put %s: read %d bytes, expected %d", key, read, size)
	}
	if _, seekErr := reader.Seek(0, io.SeekStart); seekErr != nil {
		return Info{}, fmt.Errorf("s3 put %s: rewind: %w", key, seekErr)
	}
	payloadHash := hex.EncodeToString(hash.Sum(nil))
	body := reader
	if size == 0 {
		// A nil body avoids chunked transfer encoding for empty objects.
		body = nil
	}
	resp, err := s.send(ctx, http.MethodPut, s.objectURL(key), body, size, contentType, payloadHash)
	if err != nil {
		return Info{}, fmt.Errorf("s3 put %s: %w", key, err)
	}
	defer resp.Body.Close()
	if err := s3StatusError(resp, "put", key); err != nil {
		return Info{}, err
	}
	return Info{Key: key, Size: size, ModTime: time.Now().UTC(), ContentType: contentType}, nil
}

// Stat reports one object's metadata without downloading it.
func (s *S3Store) Stat(ctx context.Context, key string) (Info, error) {
	resp, err := s.send(ctx, http.MethodHead, s.objectURL(key), nil, 0, "", emptyPayloadHash)
	if err != nil {
		return Info{}, fmt.Errorf("s3 stat %s: %w", key, err)
	}
	defer resp.Body.Close()
	if err := s3StatusError(resp, "stat", key); err != nil {
		return Info{}, err
	}
	info := Info{Key: key, ContentType: resp.Header.Get("Content-Type")}
	if resp.ContentLength >= 0 {
		info.Size = resp.ContentLength
	}
	if modified, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		info.ModTime = modified.UTC()
	}
	return info, nil
}

// Open returns a seekable reader backed by ranged GET requests.
func (s *S3Store) Open(ctx context.Context, key string) (ReadSeekCloser, Info, error) {
	info, err := s.Stat(ctx, key)
	if err != nil {
		return nil, Info{}, err
	}
	return &s3Reader{store: s, ctx: ctx, key: key, size: info.Size}, info, nil
}

// Delete removes one object.
func (s *S3Store) Delete(ctx context.Context, key string) error {
	resp, err := s.send(ctx, http.MethodDelete, s.objectURL(key), nil, 0, "", emptyPayloadHash)
	if err != nil {
		return fmt.Errorf("s3 delete %s: %w", key, err)
	}
	defer resp.Body.Close()
	return s3StatusError(resp, "delete", key)
}

// List returns objects under one prefix, bounded by s3ListLimit.
func (s *S3Store) List(ctx context.Context, prefix string) ([]Info, error) {
	var items []Info
	token := ""
	for {
		query := url.Values{}
		query.Set("list-type", "2")
		query.Set("prefix", s.listPrefix(prefix))
		query.Set("max-keys", "1000")
		if token != "" {
			query.Set("continuation-token", token)
		}
		resp, err := s.send(ctx, http.MethodGet, s.listURL(query), nil, 0, "", emptyPayloadHash)
		if err != nil {
			return nil, fmt.Errorf("s3 list %s: %w", prefix, err)
		}
		if err := s3StatusError(resp, "list", prefix); err != nil {
			resp.Body.Close()
			return nil, err
		}
		var payload listBucketResult
		decodeErr := xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&payload)
		resp.Body.Close()
		if decodeErr != nil {
			return nil, fmt.Errorf("s3 list %s: decode: %w", prefix, decodeErr)
		}
		for _, object := range payload.Contents {
			item := Info{Key: s.relativeKey(object.Key), Size: object.Size}
			if modified, err := time.Parse(time.RFC3339, object.LastModified); err == nil {
				item.ModTime = modified.UTC()
			}
			items = append(items, item)
			if len(items) >= s3ListLimit {
				return items, nil
			}
		}
		if !payload.IsTruncated || payload.NextContinuationToken == "" {
			return items, nil
		}
		token = payload.NextContinuationToken
	}
}

// send performs one signed request, retrying transient failures. The body, if
// present, is rewound before each attempt.
func (s *S3Store) send(ctx context.Context, method string, u url.URL, body io.ReadSeeker, size int64, contentType, payloadHash string) (*http.Response, error) {
	var lastErr error
	for attempt := 1; attempt <= s3RequestRetries; attempt++ {
		if body != nil && attempt > 1 {
			if _, err := body.Seek(0, io.SeekStart); err != nil {
				return nil, fmt.Errorf("rewind request body: %w", err)
			}
		}
		var reader io.Reader
		if body != nil {
			reader = body
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
		if err != nil {
			return nil, err
		}
		if body != nil {
			req.ContentLength = size
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
		if signErr := s.signer.SignHTTP(ctx, s.creds, req, payloadHash, "s3", s.region, time.Now().UTC(), disableURIPathEscaping); signErr != nil {
			return nil, fmt.Errorf("sign request: %w", signErr)
		}
		resp, err := s.client.Do(req)
		if err == nil && resp.StatusCode < http.StatusInternalServerError {
			return resp, nil
		}
		if err == nil {
			lastErr = errors.New(resp.Status)
			drainAndClose(resp.Body)
		} else {
			lastErr = err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt < s3RequestRetries {
			if err := sleepContext(ctx, time.Duration(attempt)*100*time.Millisecond); err != nil {
				return nil, err
			}
		}
	}
	return nil, lastErr
}

func disableURIPathEscaping(options *v4.SignerOptions) {
	options.DisableURIPathEscaping = true
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type s3ErrorPayload struct {
	Code string `xml:"Code"`
}

// s3StatusError maps a non-2xx response to an error, translating missing
// objects to ErrNotFound.
func s3StatusError(resp *http.Response, op, key string) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	code := ""
	if resp.Body != nil {
		var payload s3ErrorPayload
		if err := xml.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload); err == nil {
			code = payload.Code
		}
	}
	if resp.StatusCode == http.StatusNotFound || code == "NoSuchKey" || code == "NoSuchBucket" || code == "NotFound" {
		return fmt.Errorf("s3 %s %s: %w", op, key, ErrNotFound)
	}
	if code != "" {
		return fmt.Errorf("s3 %s %s: %s: %s", op, key, resp.Status, code)
	}
	return fmt.Errorf("s3 %s %s: %s", op, key, resp.Status)
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4096))
	_ = body.Close()
}

type listBucketResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
}

// s3Reader serves a range-backed view of one object. Sequential reads reuse
// the open range response; every Seek starts a fresh range request.
type s3Reader struct {
	store  *S3Store
	ctx    context.Context
	key    string
	size   int64
	offset int64
	body   io.ReadCloser
	closed bool
}

func (r *s3Reader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, os.ErrClosed
	}
	if r.offset >= r.size {
		return 0, io.EOF
	}
	if r.body == nil {
		if err := r.openBody(); err != nil {
			return 0, err
		}
	}
	n, err := r.body.Read(p)
	r.offset += int64(n)
	if err == io.EOF && r.offset < r.size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		_ = r.closeBody()
	}
	return n, err
}

func (r *s3Reader) openBody() error {
	u := r.store.objectURL(r.key)
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	if r.offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.offset))
	}
	req.Header.Set("X-Amz-Content-Sha256", emptyPayloadHash)
	if signErr := r.store.signer.SignHTTP(r.ctx, r.store.creds, req, emptyPayloadHash, "s3", r.store.region, time.Now().UTC(), disableURIPathEscaping); signErr != nil {
		return fmt.Errorf("s3 get %s: sign: %w", r.key, signErr)
	}
	resp, err := r.store.client.Do(req)
	if err != nil {
		return fmt.Errorf("s3 get %s: %w", r.key, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		defer resp.Body.Close()
		if err := s3StatusError(resp, "get", r.key); err != nil {
			return err
		}
		return fmt.Errorf("s3 get %s: %s", r.key, resp.Status)
	}
	if resp.StatusCode == http.StatusOK && r.offset > 0 {
		// The server ignored the range request; skip the leading bytes.
		if _, err := io.CopyN(io.Discard, resp.Body, r.offset); err != nil {
			resp.Body.Close()
			return fmt.Errorf("s3 get %s: skip to offset %d: %w", r.key, r.offset, err)
		}
	}
	r.body = resp.Body
	return nil
}

func (r *s3Reader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = r.size + offset
	default:
		return 0, fmt.Errorf("s3 reader: invalid whence %d", whence)
	}
	if next < 0 {
		return 0, fmt.Errorf("s3 reader: negative position %d", next)
	}
	if next != r.offset {
		_ = r.closeBody()
	}
	r.offset = next
	return next, nil
}

func (r *s3Reader) Close() error {
	r.closed = true
	return r.closeBody()
}

func (r *s3Reader) closeBody() error {
	if r.body == nil {
		return nil
	}
	err := r.body.Close()
	r.body = nil
	return err
}
