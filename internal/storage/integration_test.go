//go:build integration

package storage_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/tests3"
)

const bucket = "pgl-test"

// pathRecorder records request paths on the way through.
type pathRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (p *pathRecorder) Do(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.paths = append(p.paths, r.Host+r.URL.Path)
	p.mu.Unlock()
	return http.DefaultClient.Do(r)
}

func open(t *testing.T, srv tests3.Server, key, secret string, opts ...storage.Option) *storage.S3Store {
	t.Helper()
	opts = append(opts, storage.WithCredentials(credentials.NewStaticCredentialsProvider(key, secret, "")))
	st, err := storage.New(context.Background(), srv.Storage(""), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func random(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestConformance checks the S3 behaviour the rest of the code relies on.
func TestConformance(t *testing.T) {
	srv := tests3.Start(t, bucket, nil)
	rec := &pathRecorder{}
	st := open(t, srv, tests3.AdminKey, tests3.AdminSecret, storage.WithHTTPClient(rec))
	ctx := context.Background()

	t.Run("multipart upload of several parts and full-object get", func(t *testing.T) {
		data := random(t, 40<<20) // three parts of the default schedule
		u := st.Create(ctx, "srv/2026-12-07T020000Z/databases/big.dump.zst")
		if _, err := io.Copy(u, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		if err := u.Complete(ctx); err != nil {
			t.Fatal(err)
		}
		obj, err := st.Get(ctx, "srv/2026-12-07T020000Z/databases/big.dump.zst")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(obj.Body)
		_ = obj.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if obj.Size != int64(len(data)) || !bytes.Equal(got, data) {
			t.Errorf("object size %d (read %d), want %d; equal=%v", obj.Size, len(got), len(data), bytes.Equal(got, data))
		}
	})

	t.Run("abort leaves no pending upload", func(t *testing.T) {
		key := "srv/2026-12-07T020000Z/databases/aborted.dump.zst"
		u := st.Create(ctx, key)
		if _, err := u.Write(random(t, 20<<20)); err != nil {
			t.Fatal(err)
		}
		if len(srv.PendingUploads(t)) == 0 {
			t.Fatal("no multipart upload was started")
		}
		if err := u.Abort(); err != nil {
			t.Fatal(err)
		}
		if p := srv.PendingUploads(t); len(p) != 0 {
			t.Errorf("pending uploads after abort: %d", len(p))
		}
		if _, err := st.Get(ctx, key); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("get after abort: %v, want not found", err)
		}
	})

	t.Run("delimiter listing", func(t *testing.T) {
		for _, k := range []string{"srv/2026-12-06T020000Z/manifest.json", "srv/2026-12-05T020000Z/manifest.json", "srvx/2026-12-01T020000Z/manifest.json"} {
			if err := st.Put(ctx, k, []byte("{}")); err != nil {
				t.Fatal(err)
			}
		}
		ids, err := storage.SetIDs(ctx, st, storage.Layout{Server: "srv"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(ids, ","); got != "2026-12-07T020000Z,2026-12-06T020000Z,2026-12-05T020000Z" {
			t.Errorf("set ids = %s", got)
		}
	})

	t.Run("path-style addressing", func(t *testing.T) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if len(rec.paths) == 0 {
			t.Fatal("no requests recorded")
		}
		for _, p := range rec.paths {
			_, path, _ := strings.Cut(p, "/")
			if !strings.HasPrefix(path, bucket) || strings.HasPrefix(p, bucket+".") {
				t.Errorf("request %s does not carry the bucket in the path", p)
			}
		}
	})
}

// TestBackupNeedsWriteAccessOnly writes a set the way a backup does with
// credentials that cannot list, read or delete.
func TestBackupNeedsWriteAccessOnly(t *testing.T) {
	srv := tests3.Start(t, bucket, nil)
	writer := open(t, srv, tests3.WriterKey, tests3.WriterSecret)
	ctx := context.Background()
	l := storage.Layout{Prefix: "pg", Server: "w"}

	big := writer.Create(ctx, l.Key("2026-12-07T020000Z", storage.DatabaseKey("app")))
	if _, err := big.Write(random(t, 20<<20)); err != nil {
		t.Fatal(err)
	}
	if err := big.Complete(ctx); err != nil {
		t.Fatalf("multipart upload with write-only credentials: %v", err)
	}
	small := writer.Create(ctx, l.Key("2026-12-07T020000Z", storage.GlobalsName))
	if _, err := small.Write([]byte("roles")); err != nil {
		t.Fatal(err)
	}
	if err := small.Complete(ctx); err != nil {
		t.Fatalf("small upload with write-only credentials: %v", err)
	}
	aborted := writer.Create(ctx, l.Key("2026-12-07T020000Z", storage.DatabaseKey("bad")))
	if _, err := aborted.Write(random(t, 20<<20)); err != nil {
		t.Fatal(err)
	}
	if err := aborted.Abort(); err != nil {
		t.Fatalf("abort with write-only credentials: %v", err)
	}
	if err := writer.Put(ctx, l.Key("2026-12-07T020000Z", storage.ManifestName), []byte(`{"format_version":1}`)); err != nil {
		t.Fatalf("manifest put with write-only credentials: %v", err)
	}

	// The credentials really are write-only.
	if _, err := writer.Get(ctx, l.Key("2026-12-07T020000Z", storage.ManifestName)); err == nil {
		t.Error("write-only credentials could read")
	}
	if _, err := writer.ListPrefixes(ctx, l.ServerPath()); err == nil {
		t.Error("write-only credentials could list")
	}
	raw := srv.Client(t, tests3.WriterKey, tests3.WriterSecret)
	if _, err := raw.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(l.Key("2026-12-07T020000Z", storage.ManifestName)),
	}); err == nil {
		t.Error("write-only credentials could delete")
	}

	keys := srv.Keys(t, l.ServerPath())
	if len(keys) != 3 {
		t.Errorf("stored keys = %v, want the dump, roles file and manifest", keys)
	}
	if p := srv.PendingUploads(t); len(p) != 0 {
		t.Errorf("pending uploads: %d", len(p))
	}
}

func TestBucketMissing(t *testing.T) {
	srv := tests3.Start(t, bucket, nil)
	cfg := srv.Storage("")
	cfg.Bucket = "no-such-bucket"
	st, err := storage.New(context.Background(), cfg,
		storage.WithCredentials(credentials.NewStaticCredentialsProvider(tests3.AdminKey, tests3.AdminSecret, "")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = storage.SetIDs(context.Background(), st, storage.Layout{Server: "x"})
	if err == nil || !strings.Contains(err.Error(), "no-such-bucket") {
		t.Errorf("list error = %v, want it to name the bucket", err)
	}
	err = st.Put(context.Background(), "x/k", []byte("v"))
	if err == nil || !strings.Contains(err.Error(), "no-such-bucket") {
		t.Errorf("put error = %v, want it to name the bucket", err)
	}
	if strings.Contains(err.Error(), tests3.AdminSecret) {
		t.Error("error contains the secret key")
	}
}

// TestListAndDelete removes a set the way retention does: manifest first,
// then the rest, through the batch call.
func TestListAndDelete(t *testing.T) {
	srv := tests3.Start(t, bucket, nil)
	admin := open(t, srv, tests3.AdminKey, tests3.AdminSecret)
	ctx := context.Background()
	l := storage.Layout{Prefix: "pg", Server: "d"}
	old, keep := "2026-12-01T020000Z", "2026-12-07T020000Z"
	for _, set := range []string{old, keep} {
		for _, name := range []string{storage.ManifestName, storage.GlobalsName, storage.DatabaseKey("app"), storage.DatabaseKey("b i/g")} {
			if err := admin.Put(ctx, l.Key(set, name), []byte(name)); err != nil {
				t.Fatal(err)
			}
		}
	}

	keys, err := admin.ListKeys(ctx, l.SetPath(old))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 4 {
		t.Fatalf("listed %v, want 4 keys", keys)
	}
	if err := admin.Delete(ctx, []string{l.Key(old, storage.ManifestName)}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Delete(ctx, keys); err != nil {
		t.Fatalf("deleting the rest (including the already-deleted manifest): %v", err)
	}
	if left := srv.Keys(t, l.SetPath(old)); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if left := srv.Keys(t, l.SetPath(keep)); len(left) != 4 {
		t.Errorf("other set: %v, want 4 keys", left)
	}

	t.Run("write-only credentials", func(t *testing.T) {
		writer := open(t, srv, tests3.WriterKey, tests3.WriterSecret)
		_, err := writer.ListKeys(ctx, l.ServerPath())
		if err == nil || !strings.Contains(err.Error(), "listing") || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("list error = %v, want access denied naming the operation", err)
		}
		err = writer.Delete(ctx, []string{l.Key(keep, storage.ManifestName)})
		if err == nil || !strings.Contains(err.Error(), "deleting") {
			t.Errorf("delete error = %v, want an error naming the operation", err)
		}
		if left := srv.Keys(t, l.SetPath(keep)); len(left) != 4 {
			t.Errorf("write-only credentials deleted something: %v", left)
		}
	})
}
