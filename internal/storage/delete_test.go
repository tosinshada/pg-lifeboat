package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// listContents serves a delimiter-less listing in key order, paginated by
// pageSize. The caller holds f.mu.
func (f *fakeS3) listContents(in *s3.ListObjectsV2Input) *s3.ListObjectsV2Output {
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, aws.ToString(in.Prefix)) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	start := 0
	if in.ContinuationToken != nil {
		start, _ = strconv.Atoi(*in.ContinuationToken)
	}
	end := len(keys)
	if f.pageSize > 0 && start+f.pageSize < end {
		end = start + f.pageSize
	}
	out := &s3.ListObjectsV2Output{}
	for _, k := range keys[start:end] {
		out.Contents = append(out.Contents, types.Object{Key: aws.String(k)})
	}
	if end < len(keys) {
		out.IsTruncated = aws.Bool(true)
		out.NextContinuationToken = aws.String(strconv.Itoa(end))
	}
	return out
}

func (f *fakeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	if err := f.call("DeleteObjects"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteBatches = append(f.deleteBatches, len(in.Delete.Objects))
	out := &s3.DeleteObjectsOutput{}
	for _, o := range in.Delete.Objects {
		k := aws.ToString(o.Key)
		if code, bad := f.failKeys[k]; bad {
			out.Errors = append(out.Errors, types.Error{Key: aws.String(k), Code: aws.String(code), Message: aws.String("denied")})
			continue
		}
		delete(f.objects, k)
	}
	return out, nil
}

func (f *fakeS3) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	if err := f.call("DeleteObject"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := aws.ToString(in.Key)
	if code, bad := f.failKeys[k]; bad {
		return nil, &smithy.GenericAPIError{Code: code, Message: "denied"}
	}
	delete(f.objects, k)
	return &s3.DeleteObjectOutput{}, nil
}

func storeWithKeys(n int, prefix string) (*S3Store, *fakeS3) {
	f := newFakeS3()
	for i := range n {
		f.objects[fmt.Sprintf("%s%05d", prefix, i)] = []byte("x")
	}
	f.objects["other/keep"] = []byte("x")
	return &S3Store{api: f, bucket: "bkt", sizing: defaultSizing}, f
}

func TestListKeysPaginates(t *testing.T) {
	t.Parallel()
	s, f := storeWithKeys(7, "pg/prod/set/")
	f.pageSize = 3
	keys, err := s.ListKeys(context.Background(), "pg/prod/set/")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 7 || keys[0] != "pg/prod/set/00000" || keys[6] != "pg/prod/set/00006" {
		t.Errorf("keys = %v", keys)
	}
	if got := f.count("ListObjectsV2"); got != 3 {
		t.Errorf("ListObjectsV2 calls = %d, want 3", got)
	}
}

func TestDeleteBatchesAtOneThousand(t *testing.T) {
	t.Parallel()
	s, f := storeWithKeys(2500, "p/")
	keys, _ := s.ListKeys(context.Background(), "p/")
	if err := s.Delete(context.Background(), keys); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.deleteBatches) != "[1000 1000 500]" {
		t.Errorf("batches = %v", f.deleteBatches)
	}
	if len(f.objects) != 1 {
		t.Errorf("objects left = %d, want 1", len(f.objects))
	}
}

func TestDeleteReportsEveryFailedKey(t *testing.T) {
	t.Parallel()
	s, f := storeWithKeys(10, "p/")
	f.failKeys = map[string]string{"p/00002": "AccessDenied", "p/00007": "AccessDenied"}
	keys, _ := s.ListKeys(context.Background(), "p/")
	err := s.Delete(context.Background(), keys)
	var de *DeleteError
	if !errors.As(err, &de) || len(de.Failed) != 2 {
		t.Fatalf("err = %v, want a DeleteError with 2 keys", err)
	}
	for _, want := range []string{"s3://bkt", "2 object(s)", "p/00002", "p/00007", "AccessDenied"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if len(f.objects) != 3 {
		t.Errorf("objects left = %d, want 3 (two failed keys and other/keep)", len(f.objects))
	}
}

func TestDeleteErrorNamesAtMostFiveKeys(t *testing.T) {
	t.Parallel()
	e := &DeleteError{Bucket: "b"}
	for i := range 8 {
		e.Failed = append(e.Failed, KeyError{Key: fmt.Sprintf("k%d", i), Reason: "x"})
	}
	if msg := e.Error(); !strings.Contains(msg, "and 3 more") || strings.Contains(msg, "k5") {
		t.Errorf("message = %q", msg)
	}
}

func TestDeleteFallsBackToSingleDeletes(t *testing.T) {
	t.Parallel()
	for _, rejection := range []error{
		&smithy.GenericAPIError{Code: "NotImplemented", Message: "DeleteObjects is not implemented"},
		&smithy.GenericAPIError{Code: "InvalidRequest", Message: "Missing required header for this request: Content-MD5"},
	} {
		s, f := storeWithKeys(4, "p/")
		f.failOn["DeleteObjects"] = rejection
		keys, _ := s.ListKeys(context.Background(), "p/")
		if err := s.Delete(context.Background(), keys[:2]); err != nil {
			t.Fatalf("%v: %v", rejection, err)
		}
		if err := s.Delete(context.Background(), keys[2:]); err != nil {
			t.Fatal(err)
		}
		if got := f.count("DeleteObjects"); got != 1 {
			t.Errorf("%v: DeleteObjects calls = %d, want 1 (not retried after the fallback)", rejection, got)
		}
		if got := f.count("DeleteObject"); got != 4 {
			t.Errorf("%v: DeleteObject calls = %d, want 4", rejection, got)
		}
		if len(f.objects) != 1 {
			t.Errorf("%v: objects left = %d", rejection, len(f.objects))
		}
	}
}

func TestDeleteOtherErrorsAreNotRetried(t *testing.T) {
	t.Parallel()
	s, f := storeWithKeys(2, "p/")
	f.failOn["DeleteObjects"] = &smithy.GenericAPIError{Code: "AccessDenied", Message: "no"}
	err := s.Delete(context.Background(), []string{"p/00000"})
	if err == nil {
		t.Fatal("Delete succeeded")
	}
	if f.count("DeleteObject") != 0 {
		t.Error("fell back to single deletes on AccessDenied")
	}
}
