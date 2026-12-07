package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// fakeS3 is an in-memory implementation of s3API with failure injection.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	uploads map[string]map[int32][]byte
	calls   []string
	nextID  int
	failOn  map[string]error // operation name -> error
	// failKeys makes deletes of these keys fail with the given code.
	failKeys map[string]string
	// pageSize limits listed contents per page; 0 means unlimited.
	pageSize int
	// deleteBatches records the size of each DeleteObjects request.
	deleteBatches []int
	partHook      func(num int32) // called inside UploadPart
	inFlight      int
	peakSeen      int
}

func newFakeS3() *fakeS3 {
	return &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int32][]byte{}, failOn: map[string]error{}}
}

func (f *fakeS3) call(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op)
	return f.failOn[op]
}

func (f *fakeS3) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == op {
			n++
		}
	}
	return n
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if err := f.call("PutObject"); err != nil {
		return nil, err
	}
	b, _ := io.ReadAll(in.Body)
	f.mu.Lock()
	f.objects[*in.Key] = b
	f.mu.Unlock()
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if err := f.call("GetObject"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[*in.Key]
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "NoSuchKey", Message: "not found"}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(b)), ContentLength: aws.Int64(int64(len(b)))}, nil
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if err := f.call("ListObjectsV2"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.Delimiter == nil {
		return f.listContents(in), nil
	}
	seen := map[string]bool{}
	var out []types.CommonPrefix
	for k := range f.objects {
		rest, ok := strings.CutPrefix(k, *in.Prefix)
		if !ok {
			continue
		}
		if dir, _, ok := strings.Cut(rest, "/"); ok && !seen[dir] {
			seen[dir] = true
			out = append(out, types.CommonPrefix{Prefix: aws.String(*in.Prefix + dir + "/")})
		}
	}
	return &s3.ListObjectsV2Output{CommonPrefixes: out}, nil
}

func (f *fakeS3) CreateMultipartUpload(_ context.Context, _ *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	if err := f.call("CreateMultipartUpload"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("upload-%d", f.nextID)
	f.uploads[id] = map[int32][]byte{}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String(id)}, nil
}

func (f *fakeS3) UploadPart(ctx context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	b, _ := io.ReadAll(in.Body)
	f.mu.Lock()
	f.inFlight += len(b)
	if f.inFlight > f.peakSeen {
		f.peakSeen = f.inFlight
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inFlight -= len(b)
		f.mu.Unlock()
	}()
	if f.partHook != nil {
		f.partHook(*in.PartNumber)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.call("UploadPart"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads[*in.UploadId][*in.PartNumber] = b
	return &s3.UploadPartOutput{ETag: aws.String(fmt.Sprintf("etag-%d", *in.PartNumber))}, nil
}

func (f *fakeS3) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	if err := f.call("CompleteMultipartUpload"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := f.uploads[*in.UploadId]
	var nums []int
	for n := range parts {
		nums = append(nums, int(n))
	}
	sort.Ints(nums)
	if len(nums) != len(in.MultipartUpload.Parts) {
		return nil, fmt.Errorf("completing with %d parts, %d uploaded", len(in.MultipartUpload.Parts), len(nums))
	}
	var b []byte
	for i, n := range nums {
		if aws.ToInt32(in.MultipartUpload.Parts[i].PartNumber) != int32(n) { //nolint:gosec // test
			return nil, errors.New("parts out of order")
		}
		b = append(b, parts[int32(n)]...) //nolint:gosec // test
	}
	f.objects[*in.Key] = b
	delete(f.uploads, *in.UploadId)
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (f *fakeS3) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	if err := f.call("AbortMultipartUpload"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.uploads, *in.UploadId)
	return &s3.AbortMultipartUploadOutput{}, nil
}

func (f *fakeS3) pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads)
}

// small sizing: 1 KiB parts doubling every 3 parts up to 8 KiB, 4 KiB budget.
var testSizing = sizing{basePart: 1024, partsPerTier: 3, maxPart: 8192, maxParts: 20, budget: 4096}

func testStore(f *fakeS3, z sizing) *S3Store {
	return &S3Store{api: f, bucket: "bkt", sizing: z}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPartSizeSchedule(t *testing.T) {
	t.Parallel()
	z := defaultSizing
	tests := map[int]int{
		1: 16 * mib, 1000: 16 * mib, 1001: 32 * mib, 2000: 32 * mib, 2001: 64 * mib,
		3001: 128 * mib, 4000: 128 * mib, 4001: 256 * mib, 5000: 256 * mib, 5001: 512 * mib, 10000: 512 * mib,
	}
	for n, want := range tests {
		if got := z.partSize(n); got != want {
			t.Errorf("partSize(%d) = %d MiB, want %d MiB", n, got/mib, want/mib)
		}
	}
	// At least 2 TiB fits, about 2.9 TiB in all.
	if limit := z.maxObject(); limit < 2<<40 || limit > 3<<40 {
		t.Errorf("largest object = %d bytes, want between 2 and 3 TiB", limit)
	}
}

func TestSmallStreamUsesOnePut(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := testStore(f, testSizing)
	data := randomBytes(t, 1024) // exactly one buffer
	u := st.Create(context.Background(), "k")
	if _, err := u.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := u.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.count("PutObject") != 1 || f.count("CreateMultipartUpload") != 0 {
		t.Errorf("calls = %v", f.calls)
	}
	if !bytes.Equal(f.objects["k"], data) {
		t.Error("stored bytes differ")
	}
}

func TestMultipartScheduleAndBudget(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	// Slow parts so that the budget, not the network, bounds what is in
	// flight.
	f.partHook = func(int32) { time.Sleep(5 * time.Millisecond) }
	st := testStore(f, testSizing)
	// 3x1K + 3x2K + 3x4K + 3x8K = 45 KiB, plus a tail.
	data := randomBytes(t, 45*1024+100)
	u := st.Create(context.Background(), "big")
	// Write in odd-sized chunks.
	for off := 0; off < len(data); {
		n := min(777, len(data)-off)
		if _, err := u.Write(data[off : off+n]); err != nil {
			t.Fatal(err)
		}
		off += n
	}
	if f.count("CompleteMultipartUpload") != 0 {
		t.Fatal("upload completed before Complete was called")
	}
	if err := u.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.objects["big"], data) {
		t.Fatal("stored bytes differ")
	}
	if got := f.count("UploadPart"); got != 13 {
		t.Errorf("parts = %d, want 13", got)
	}
	up := u.(*upload)
	// Budget 4 KiB, but an 8 KiB part goes alone: in flight is at most
	// max(budget, largest part), plus the part being filled.
	limit := 8192 + 8192
	if up.peak > limit {
		t.Errorf("peak buffered = %d, want at most %d", up.peak, limit)
	}
	if f.peakSeen > 8192 {
		t.Errorf("peak in flight at the server = %d, want at most %d", f.peakSeen, 8192)
	}
	if f.pending() != 0 {
		t.Error("a multipart upload is left pending")
	}
}

func TestTooLargeObjectFails(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	z := sizing{basePart: 16, partsPerTier: 100, maxPart: 16, maxParts: 3, budget: 64}
	st := testStore(f, z)
	u := st.Create(context.Background(), "k")
	_, err := u.Write(randomBytes(t, 16*3+1))
	if err == nil || !strings.Contains(err.Error(), "largest storable size") {
		t.Fatalf("error = %v", err)
	}
	if err := u.Abort(); err != nil {
		t.Fatal(err)
	}
	if f.count("AbortMultipartUpload") != 1 || f.pending() != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestAbortOnFailure(t *testing.T) {
	t.Parallel()
	boom := &smithy.GenericAPIError{Code: "InternalError", Message: "boom"}
	for _, op := range []string{"CreateMultipartUpload", "UploadPart", "CompleteMultipartUpload"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			f := newFakeS3()
			f.failOn[op] = boom
			st := testStore(f, testSizing)
			u := st.Create(context.Background(), "db.dump.zst")
			_, werr := u.Write(randomBytes(t, 5000))
			cerr := u.Complete(context.Background())
			if werr == nil && cerr == nil {
				t.Fatal("no error reported")
			}
			if cerr == nil {
				t.Error("Complete succeeded after a failure")
			}
			msg := cerr.Error()
			if !strings.Contains(msg, "s3://bkt/db.dump.zst") {
				t.Errorf("error %q does not name bucket and key", msg)
			}
			_ = u.Abort()
			if _, ok := f.objects["db.dump.zst"]; ok {
				t.Error("an object exists after the failure")
			}
			if f.pending() != 0 {
				t.Error("a multipart upload is left pending")
			}
			// Once a multipart upload exists, the failure aborts it. A failed
			// create returns no upload id, so there is nothing to abort.
			wantAborts := 1
			if op == "CreateMultipartUpload" {
				wantAborts = 0
			}
			if got := f.count("AbortMultipartUpload"); got != wantAborts {
				t.Errorf("abort calls = %d, want %d (calls %v)", got, wantAborts, f.calls)
			}
			if f.count("CompleteMultipartUpload") > 0 && op != "CompleteMultipartUpload" {
				t.Error("complete was called after an earlier failure")
			}
		})
	}
}

func TestNoCompleteWithoutRequest(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := testStore(f, testSizing)
	u := st.Create(context.Background(), "k")
	if _, err := u.Write(randomBytes(t, 5000)); err != nil {
		t.Fatal(err)
	}
	// The writer decides the data is not whole: abort instead of complete.
	if err := u.Abort(); err != nil {
		t.Fatal(err)
	}
	if f.count("CompleteMultipartUpload") != 0 || f.count("AbortMultipartUpload") != 1 || f.pending() != 0 {
		t.Errorf("calls = %v", f.calls)
	}
	if _, ok := f.objects["k"]; ok {
		t.Error("object exists")
	}
}

func TestCancellationAborts(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	block := make(chan struct{})
	f.partHook = func(int32) { <-block }
	st := testStore(f, testSizing)
	ctx, cancel := context.WithCancel(context.Background())
	u := st.Create(ctx, "k")
	errc := make(chan error, 1)
	go func() {
		_, err := u.Write(randomBytes(t, 20000)) // blocks on the budget
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	close(block)
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("write error = %v, want cancellation", err)
	}
	if err := u.Abort(); err != nil {
		t.Fatal(err)
	}
	if f.count("AbortMultipartUpload") != 1 || f.pending() != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestReadSide(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := testStore(f, testSizing)
	f.objects["p/s/2026-12-07T020000Z/manifest.json"] = []byte("{}")
	f.objects["p/s/2026-12-06T020000Z/databases/a.dump.zst"] = []byte("x")
	f.objects["p/s2/2026-12-01T020000Z/manifest.json"] = []byte("{}")
	ids, err := SetIDs(context.Background(), st, Layout{Prefix: "p", Server: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "2026-12-07T020000Z,2026-12-06T020000Z" {
		t.Errorf("ids = %v", ids)
	}
	obj, err := st.Get(context.Background(), "p/s/2026-12-06T020000Z/databases/a.dump.zst")
	if err != nil || obj.Size != 1 {
		t.Fatalf("get = %v, %v", obj, err)
	}
	_ = obj.Body.Close()
	_, err = st.Get(context.Background(), "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("missing object error = %v", err)
	}
}

func TestBucketMissingError(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.failOn["ListObjectsV2"] = &smithy.GenericAPIError{Code: "NoSuchBucket", Message: "The specified bucket does not exist"}
	_, err := SetIDs(context.Background(), testStore(f, testSizing), Layout{Server: "s"})
	if err == nil || !strings.Contains(err.Error(), `bucket "bkt" does not exist`) {
		t.Errorf("error = %v", err)
	}
}
