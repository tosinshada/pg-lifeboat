package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// s3API is the part of the S3 client the store uses; tests substitute a
// fake.
type s3API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(ctx context.Context, in *s3.UploadPartInput, opts ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(ctx context.Context, in *s3.CompleteMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, in *s3.AbortMultipartUploadInput, opts ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, opts ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
	DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, opts ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// S3Store is a Store backed by an S3-compatible bucket.
type S3Store struct {
	api    s3API
	bucket string
	sizing sizing
	// singleDeletes is set once the endpoint has rejected DeleteObjects.
	singleDeletes atomic.Bool
}

// ErrNoCredentials is wrapped by the error returned when no credential
// source provides credentials.
var ErrNoCredentials = errors.New("no storage credentials were found: set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, " +
	"or provide a shared configuration file, a web identity token, or a container or instance role")

// Option adjusts how the S3 client is built. Tests use it to inject
// credentials or an HTTP client.
type Option = awsconfig.LoadOptionsFunc

// WithHTTPClient sends requests through c.
func WithHTTPClient(c aws.HTTPClient) Option {
	return awsconfig.WithHTTPClient(c)
}

// WithCredentials uses p instead of the default credential chain.
func WithCredentials(p aws.CredentialsProvider) Option {
	return awsconfig.WithCredentialsProvider(p)
}

// New builds a store from the storage settings. Credentials come from the
// SDK's default chain (AWS_* variables, shared config, web identity,
// container and instance roles); New fails with ErrNoCredentials when none
// can be obtained.
func New(ctx context.Context, st config.Storage, opts ...Option) (*S3Store, error) {
	loadOpts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(st.Region)}
	for _, o := range opts {
		loadOpts = append(loadOpts, o)
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("loading storage configuration: %w", err)
	}
	if awsCfg.Credentials == nil {
		return nil, ErrNoCredentials
	}
	if _, err := awsCfg.Credentials.Retrieve(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("obtaining storage credentials: %w", ctx.Err())
		}
		return nil, fmt.Errorf("%w (%s)", ErrNoCredentials, credentialCause(err))
	}
	client := s3.NewFromConfig(awsCfg, clientOptions(st))
	return &S3Store{api: client, bucket: st.Bucket, sizing: defaultSizing}, nil
}

// credentialCause shortens a credential-chain error to its last part.
func credentialCause(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && i+2 < len(msg) {
		return msg[i+2:]
	}
	return msg
}

// clientOptions applies the endpoint and addressing settings.
func clientOptions(st config.Storage) func(*s3.Options) {
	return func(o *s3.Options) {
		o.UsePathStyle = st.ForcePathStyle
		if st.Endpoint != "" {
			o.BaseEndpoint = aws.String(st.Endpoint)
			// Checksums added by default since early 2025 are rejected by
			// some S3-compatible services; send and check them only where
			// the API requires it.
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
	}
}

// Bucket implements Store.
func (s *S3Store) Bucket() string { return s.bucket }

func (s *S3Store) location(key string) string { return "s3://" + s.bucket + "/" + key }

// Put implements Store.
func (s *S3Store) Put(ctx context.Context, key string, data []byte) error {
	_, err := s.api.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
	})
	if err != nil {
		return s.wrap("writing", key, err)
	}
	return nil
}

// Get implements Store.
func (s *S3Store) Get(ctx context.Context, key string) (*Object, error) {
	out, err := s.api.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, s.wrap("reading", key, err)
	}
	return &Object{Body: out.Body, Size: aws.ToInt64(out.ContentLength)}, nil
}

// ListPrefixes implements Store.
func (s *S3Store) ListPrefixes(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	in := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix), Delimiter: aws.String("/")}
	for {
		page, err := s.api.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, s.wrap("listing", prefix, err)
		}
		for _, cp := range page.CommonPrefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(cp.Prefix), prefix), "/")
			if name != "" {
				out = append(out, name)
			}
		}
		if !aws.ToBool(page.IsTruncated) || page.NextContinuationToken == nil {
			return out, nil
		}
		in.ContinuationToken = page.NextContinuationToken
	}
}

// wrap turns an SDK error into one that names the bucket and key and says
// what went wrong, without the SDK's request details.
func (s *S3Store) wrap(op, key string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s %s: %w", op, s.location(key), err)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchBucket":
			return fmt.Errorf("%s %s: bucket %q does not exist", op, s.location(key), s.bucket)
		case "NoSuchKey", "NotFound":
			return fmt.Errorf("%s %s: %w", op, s.location(key), ErrNotFound)
		case "AccessDenied", "Forbidden":
			return fmt.Errorf("%s %s: access denied (%s)", op, s.location(key), apiErr.ErrorMessage())
		}
		msg := apiErr.ErrorMessage()
		if msg == "" {
			msg = apiErr.ErrorCode()
		}
		return fmt.Errorf("%s %s: %s (%s)", op, s.location(key), msg, apiErr.ErrorCode())
	}
	var respErr interface{ HTTPStatusCode() int }
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return fmt.Errorf("%s %s: %w", op, s.location(key), ErrNotFound)
	}
	return fmt.Errorf("%s %s: %w", op, s.location(key), err)
}
