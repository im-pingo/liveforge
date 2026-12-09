package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/im-pingo/liveforge/config"
)

const s3ListLimit = 100000

// S3Store stores objects in an S3-compatible bucket. Keys are prefixed with
// the configured storage prefix.
type S3Store struct {
	client *s3.Client
	bucket string
	prefix string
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
	options := s3.Options{
		Region:                     cfg.Region,
		Credentials:                staticCredentials{value: aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey, SessionToken: sessionToken, Source: "liveforge-env"}},
		UsePathStyle:               cfg.PathStyle,
		AppID:                      "liveforge",
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}
	if endpoint := strings.TrimSpace(cfg.Endpoint); endpoint != "" {
		if !strings.Contains(endpoint, "://") {
			scheme := "https"
			if cfg.Insecure {
				scheme = "http"
			}
			endpoint = scheme + "://" + endpoint
		}
		options.BaseEndpoint = aws.String(endpoint)
	}
	return &S3Store{client: s3.New(options), bucket: cfg.Bucket, prefix: cfg.Prefix}, nil
}

type staticCredentials struct {
	value aws.Credentials
}

func (c staticCredentials) Retrieve(context.Context) (aws.Credentials, error) {
	return c.value, nil
}

// Backend identifies the storage backend.
func (s *S3Store) Backend() string { return "s3" }

// Close releases client resources; the S3 client has none.
func (s *S3Store) Close() error { return nil }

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

// Put uploads one object. The reader should be seekable so the SDK can retry.
func (s *S3Store) Put(ctx context.Context, key string, reader io.Reader, size int64, contentType string) (Info, error) {
	if size < 0 {
		return Info{}, fmt.Errorf("s3 put %s: size is required", key)
	}
	input := &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(s.objectKey(key)),
		Body:          reader,
		ContentLength: aws.Int64(size),
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	if _, err := s.client.PutObject(ctx, input); err != nil {
		return Info{}, fmt.Errorf("s3 put %s: %w", key, err)
	}
	return Info{Key: key, Size: size, ModTime: time.Now().UTC(), ContentType: contentType}, nil
}

// Stat reports one object's metadata without downloading it.
func (s *S3Store) Stat(ctx context.Context, key string) (Info, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		return Info{}, fmt.Errorf("s3 stat %s: %w", key, mapS3Error(err))
	}
	info := Info{Key: key, ContentType: aws.ToString(out.ContentType)}
	if out.ContentLength != nil {
		info.Size = *out.ContentLength
	}
	if out.LastModified != nil {
		info.ModTime = out.LastModified.UTC()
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
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	}); err != nil {
		return fmt.Errorf("s3 delete %s: %w", key, mapS3Error(err))
	}
	return nil
}

// List returns objects under one prefix, bounded by s3ListLimit.
func (s *S3Store) List(ctx context.Context, prefix string) ([]Info, error) {
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(s.listPrefix(prefix)),
	})
	var items []Info
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("s3 list %s: %w", prefix, err)
		}
		for _, object := range page.Contents {
			item := Info{
				Key:  s.relativeKey(aws.ToString(object.Key)),
				Size: aws.ToInt64(object.Size),
			}
			if object.LastModified != nil {
				item.ModTime = object.LastModified.UTC()
			}
			items = append(items, item)
			if len(items) >= s3ListLimit {
				return items, nil
			}
		}
	}
	return items, nil
}

func mapS3Error(err error) error {
	if err == nil {
		return nil
	}
	var notFound *s3types.NotFound
	var noSuchKey *s3types.NoSuchKey
	if errors.As(err, &notFound) || errors.As(err, &noSuchKey) {
		return ErrNotFound
	}
	return err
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
	input := &s3.GetObjectInput{
		Bucket: aws.String(r.store.bucket),
		Key:    aws.String(r.store.objectKey(r.key)),
	}
	if r.offset > 0 {
		input.Range = aws.String(fmt.Sprintf("bytes=%d-", r.offset))
	}
	output, err := r.store.client.GetObject(r.ctx, input)
	if err != nil {
		return fmt.Errorf("s3 get %s: %w", r.key, mapS3Error(err))
	}
	r.body = output.Body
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
