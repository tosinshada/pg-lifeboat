package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// recordingClient answers every request with an empty 200 and records the
// URLs it was sent to.
type recordingClient struct {
	mu   sync.Mutex
	urls []string
	hdrs []http.Header
}

func (c *recordingClient) Do(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.urls = append(c.urls, r.URL.String())
	c.hdrs = append(c.hdrs, r.Header.Clone())
	c.mu.Unlock()
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

var staticCreds = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
	return aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "secret-key-marker", Source: "test"}, nil
})

func TestEndpointAndAddressingStyle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		storage config.Storage
		want    string
	}{
		{"custom endpoint, path style", config.Storage{Bucket: "bkt", Region: "us-east-1", Endpoint: "http://seaweedfs:8333", ForcePathStyle: true},
			"http://seaweedfs:8333/bkt/pg/obj"},
		{"custom endpoint, virtual hosted", config.Storage{Bucket: "bkt", Region: "us-east-1", Endpoint: "http://s3.example.com:8333"},
			"http://bkt.s3.example.com:8333/pg/obj"},
		{"Amazon S3", config.Storage{Bucket: "bkt", Region: "eu-west-2"},
			"https://bkt.s3.eu-west-2.amazonaws.com/pg/obj"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			hc := &recordingClient{}
			st, err := New(context.Background(), tt.storage, WithHTTPClient(hc), WithCredentials(staticCreds))
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Put(context.Background(), "pg/obj", []byte("data")); err != nil {
				t.Fatal(err)
			}
			if len(hc.urls) != 1 || !strings.HasPrefix(hc.urls[0], tt.want) {
				t.Errorf("request URLs = %v, want %s", hc.urls, tt.want)
			}
			if tt.storage.Endpoint != "" {
				for k := range hc.hdrs[0] {
					if strings.HasPrefix(strings.ToLower(k), "x-amz-checksum-") || strings.EqualFold(k, "x-amz-sdk-checksum-algorithm") {
						t.Errorf("custom endpoint request carries checksum header %s", k)
					}
				}
			}
		})
	}
}

func TestMissingCredentials(t *testing.T) {
	t.Parallel()
	failing := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("failed to refresh cached credentials: no EC2 IMDS role found")
	})
	_, err := New(context.Background(), config.Storage{Bucket: "b", Region: "us-east-1"}, WithCredentials(failing))
	if !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("error = %v, want ErrNoCredentials", err)
	}
	if !strings.Contains(err.Error(), "no storage credentials were found") {
		t.Errorf("error %q does not say that no credentials were found", err)
	}
}

func TestMissingCredentialsFromTheRealChain(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "",
		"AWS_CONFIG_FILE": dir + "/none", "AWS_SHARED_CREDENTIALS_FILE": dir + "/none",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_WEB_IDENTITY_TOKEN_FILE": "", "AWS_ROLE_ARN": "",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "", "AWS_CONTAINER_CREDENTIALS_FULL_URI": "",
	} {
		t.Setenv(k, v)
	}
	_, err := New(context.Background(), config.Storage{Bucket: "b", Region: "us-east-1"})
	if !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("error = %v, want ErrNoCredentials", err)
	}
}
