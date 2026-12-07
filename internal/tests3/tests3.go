//go:build integration || e2e

// Package tests3 starts a throwaway S3-compatible server (SeaweedFS) for
// integration and end-to-end tests.
package tests3

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// Image is the SeaweedFS image, version 4.56, pinned by digest.
const Image = "chrislusf/seaweedfs:4.56@sha256:01e431db4f26c46be5c9a038e52931e7a067066b4d1fa3cbf08f720481f8466d"

// Alias is the server's host name on a test network.
const Alias = "s3"

const port = "8333"

// Credentials of the test identities. They exist only inside the test
// server.
//
//nolint:gosec // test-only credentials
const (
	AdminKey     = "pgl-admin"
	AdminSecret  = "pgl-admin-secret-0123456789"
	WriterKey    = "pgl-writer"
	WriterSecret = "pgl-writer-secret-0123456789"
	ReaderKey    = "pgl-reader"
	ReaderSecret = "pgl-reader-secret-0123456789"
)

// Server is a running S3 test server with one bucket.
type Server struct {
	// Endpoint is reachable from the test process.
	Endpoint string
	// NetworkEndpoint is reachable from containers on the network passed to
	// Start, or empty.
	NetworkEndpoint string
	Bucket          string
	ctr             testcontainers.Container
}

// identities: an administrator; a writer whose only permissions are the
// AWS-style policy a write-only backup credential gets (s3:PutObject, which
// covers multipart parts and completion, and s3:AbortMultipartUpload); and
// a reader with read and list access.
func identities(bucket string) string {
	writeOnly := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow",`+
		`"Action":["s3:PutObject","s3:AbortMultipartUpload"],"Resource":["arn:aws:s3:::%s/*"]}]}`, bucket)
	cfg := map[string]any{
		"identities": []map[string]any{
			{"name": "admin", "credentials": []map[string]string{{"accessKey": AdminKey, "secretKey": AdminSecret}},
				"actions": []string{"Admin", "Read", "List", "Tagging", "Write"}},
			{"name": "writer", "credentials": []map[string]string{{"accessKey": WriterKey, "secretKey": WriterSecret}},
				"policyNames": []string{"write-only"}},
			{"name": "reader", "credentials": []map[string]string{{"accessKey": ReaderKey, "secretKey": ReaderSecret}},
				"actions": []string{"Read:" + bucket, "List:" + bucket}},
		},
		"policies": []map[string]string{{"name": "write-only", "content": writeOnly}},
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Start runs SeaweedFS with a bucket named bucket. When nw is not nil the
// server joins it under the alias "s3".
func Start(t *testing.T, bucket string, nw *testcontainers.DockerNetwork) Server {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	req := testcontainers.ContainerRequest{
		Image:        Image,
		ExposedPorts: []string{port + "/tcp"},
		Cmd: []string{"server", "-dir=/data", "-s3", "-s3.port=" + port,
			"-s3.config=/etc/seaweedfs/s3.json", "-s3.autoCreateBucket=false", "-master.volumeSizeLimitMB=256"},
		Files: []testcontainers.ContainerFile{{
			Reader: strings.NewReader(identities(bucket)), ContainerFilePath: "/etc/seaweedfs/s3.json", FileMode: 0o644,
		}},
		WaitingFor: wait.ForListeningPort(port + "/tcp").WithStartupTimeout(2 * time.Minute),
	}
	opts := []testcontainers.ContainerCustomizer{}
	if nw != nil {
		opts = append(opts, network.WithNetwork([]string{Alias}, nw))
	}
	gcr := testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true}
	for _, o := range opts {
		if err := o.Customize(&gcr); err != nil {
			t.Fatal(err)
		}
	}
	ctr, err := testcontainers.GenericContainer(ctx, gcr)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("starting %s: %v", Image, err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := ctr.MappedPort(ctx, port+"/tcp")
	if err != nil {
		t.Fatal(err)
	}
	srv := Server{Endpoint: fmt.Sprintf("http://%s:%d", host, mapped.Num()), Bucket: bucket, ctr: ctr}
	if nw != nil {
		srv.NetworkEndpoint = "http://" + Alias + ":" + port
	}

	// The S3 gateway listens before the filer behind it is ready; retry
	// bucket creation until it succeeds.
	admin := srv.Client(t, AdminKey, AdminSecret)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, err = admin.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
		if err == nil || strings.Contains(err.Error(), "BucketAlreadyExists") || strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("creating bucket %s: %v", bucket, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return srv
}

// Storage returns storage settings for the server, from the test process.
func (s Server) Storage(prefix string) config.Storage {
	return config.Storage{Bucket: s.Bucket, Prefix: prefix, Endpoint: s.Endpoint, Region: "us-east-1", ForcePathStyle: true}
}

// Client returns an S3 client for the server with the given keys.
func (s Server) Client(t *testing.T, key, secret string) *s3.Client {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(key, secret, "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(s.Endpoint)
		o.UsePathStyle = true
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

// Keys lists every object key under prefix.
func (s Server) Keys(t *testing.T, prefix string) []string {
	t.Helper()
	c := s.Client(t, AdminKey, AdminSecret)
	var keys []string
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: aws.String(s.Bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(context.Background())
		if err != nil {
			t.Fatalf("listing %s: %v", prefix, err)
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys
}

// PendingUploads lists the multipart uploads not yet completed or aborted.
func (s Server) PendingUploads(t *testing.T) []types.MultipartUpload {
	t.Helper()
	c := s.Client(t, AdminKey, AdminSecret)
	out, err := c.ListMultipartUploads(context.Background(), &s3.ListMultipartUploadsInput{Bucket: aws.String(s.Bucket)})
	if err != nil {
		t.Fatalf("listing multipart uploads: %v", err)
	}
	return out.Uploads
}
