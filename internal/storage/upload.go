package storage

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const mib = 1 << 20

// sizing holds the uploader's part-size schedule and memory budget. Tests
// shrink it; production uses defaultSizing.
type sizing struct {
	// basePart is the size of parts 1 to partsPerTier.
	basePart int
	// partsPerTier parts are sent at each size before it doubles.
	partsPerTier int
	// maxPart caps the part size.
	maxPart int
	// maxParts is S3's limit on the number of parts.
	maxParts int
	// budget bounds the bytes of parts in flight; a part larger than the
	// budget is sent alone.
	budget int
}

// defaultSizing: 16 MiB parts, doubling every 1,000 parts up to 512 MiB,
// which stores about 2.9 TiB in 10,000 parts, with 64 MiB in flight.
var defaultSizing = sizing{basePart: 16 * mib, partsPerTier: 1000, maxPart: 512 * mib, maxParts: 10000, budget: 64 * mib}

// partSize returns the size of part n (1-based).
func (z sizing) partSize(n int) int {
	size := z.basePart
	for tier := (n - 1) / z.partsPerTier; tier > 0 && size < z.maxPart; tier-- {
		size *= 2
	}
	if size > z.maxPart {
		size = z.maxPart
	}
	return size
}

// maxObject is the largest object the schedule can store.
func (z sizing) maxObject() int64 {
	var total int64
	for n := 1; n <= z.maxParts; n++ {
		total += int64(z.partSize(n))
	}
	return total
}

// abortTimeout bounds AbortMultipartUpload, which runs on a context that
// survives the cancelled run.
const abortTimeout = 30 * time.Second

// upload implements Upload on the low-level multipart API.
type upload struct {
	s   *S3Store
	key string
	// ctx governs part uploads; cancel stops them on abort.
	ctx    context.Context
	cancel context.CancelFunc

	buf     []byte // the part being filled
	partNum int    // parts dispatched so far
	id      string // multipart upload id, once created
	done    bool   // completed or aborted

	mu       sync.Mutex
	cond     *sync.Cond
	inFlight int
	parts    []types.CompletedPart
	err      error
	wg       sync.WaitGroup

	// peak is the largest number of buffered bytes seen (in flight plus
	// the part being filled), for tests.
	peak int
}

// Create implements Store.
func (s *S3Store) Create(ctx context.Context, key string) Upload {
	uctx, cancel := context.WithCancel(ctx)
	u := &upload{s: s, key: key, ctx: uctx, cancel: cancel}
	u.cond = sync.NewCond(&u.mu)
	// Wake a dispatch waiting for budget when the run is cancelled.
	context.AfterFunc(uctx, func() { u.cond.Broadcast() })
	return u
}

func (u *upload) location() string { return u.s.location(u.key) }

// Write buffers p, sending each part once it is full and more data follows.
func (u *upload) Write(p []byte) (int, error) {
	if u.done {
		return 0, fmt.Errorf("writing %s: upload already finished", u.location())
	}
	written := 0
	for len(p) > 0 {
		if err := u.failure(); err != nil {
			return written, err
		}
		if u.buf == nil {
			if u.partNum >= u.s.sizing.maxParts {
				return written, u.tooLarge()
			}
			u.buf = make([]byte, 0, u.s.sizing.partSize(u.partNum+1))
		}
		if len(u.buf) == cap(u.buf) {
			if err := u.dispatch(); err != nil {
				return written, err
			}
			continue
		}
		n := copy(u.buf[len(u.buf):cap(u.buf)], p)
		u.buf = u.buf[:len(u.buf)+n]
		p = p[n:]
		written += n
	}
	return written, nil
}

func (u *upload) failure() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return u.err
	}
	return u.ctx.Err()
}

func (u *upload) setErr(err error) {
	u.mu.Lock()
	if u.err == nil {
		u.err = err
	}
	u.mu.Unlock()
	u.cond.Broadcast()
}

func (u *upload) tooLarge() error {
	err := fmt.Errorf("writing %s: object exceeds the largest storable size (%d parts, about %.1f TiB)",
		u.location(), u.s.sizing.maxParts, float64(u.s.sizing.maxObject())/(1<<40))
	u.setErr(err)
	return err
}

// dispatch sends the filled buffer as the next part, waiting for room in
// the memory budget first.
func (u *upload) dispatch() error {
	if u.id == "" {
		out, err := u.s.api.CreateMultipartUpload(u.ctx, &s3.CreateMultipartUploadInput{
			Bucket: aws.String(u.s.bucket), Key: aws.String(u.key),
		})
		if err != nil {
			err = u.s.wrap("starting upload to", u.key, err)
			u.setErr(err)
			return err
		}
		u.id = aws.ToString(out.UploadId)
	}

	data := u.buf
	u.buf = nil
	u.partNum++
	num := int32(u.partNum) //nolint:gosec // bounded by maxParts

	u.mu.Lock()
	for u.err == nil && u.ctx.Err() == nil && u.inFlight > 0 && u.inFlight+len(data) > u.s.sizing.budget {
		u.cond.Wait()
	}
	if u.err != nil || u.ctx.Err() != nil {
		err := u.err
		if err == nil {
			err = u.ctx.Err()
		}
		u.mu.Unlock()
		return err
	}
	u.inFlight += len(data)
	// The next part's buffer is allocated after this returns.
	if total := u.inFlight + u.s.sizing.partSize(u.partNum+1); total > u.peak {
		u.peak = total
	}
	u.mu.Unlock()

	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		out, err := u.s.api.UploadPart(u.ctx, &s3.UploadPartInput{
			Bucket: aws.String(u.s.bucket), Key: aws.String(u.key), UploadId: aws.String(u.id),
			PartNumber: aws.Int32(num), Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))),
		})
		u.mu.Lock()
		u.inFlight -= len(data)
		if err == nil {
			u.parts = append(u.parts, types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(num)})
		}
		u.mu.Unlock()
		if err != nil {
			u.setErr(u.s.wrap(fmt.Sprintf("uploading part %d of", num), u.key, err))
		}
		u.cond.Broadcast()
	}()
	return nil
}

// Complete sends what is buffered and finishes the object. On failure the
// upload is aborted.
func (u *upload) Complete(ctx context.Context) error {
	if u.done {
		return fmt.Errorf("writing %s: upload already finished", u.location())
	}
	if u.id == "" {
		// The whole stream fitted in the first buffer: one request.
		if err := u.failure(); err != nil {
			_ = u.Abort()
			return err
		}
		err := u.s.Put(ctx, u.key, u.buf)
		u.done = true
		u.cancel()
		u.buf = nil
		return err
	}
	if len(u.buf) > 0 {
		if err := u.dispatch(); err != nil {
			_ = u.Abort()
			return err
		}
	}
	u.wg.Wait()
	if err := u.failure(); err != nil {
		_ = u.Abort()
		return err
	}
	parts := u.sortedParts()
	_, err := u.s.api.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(u.s.bucket), Key: aws.String(u.key), UploadId: aws.String(u.id),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	if err != nil {
		err = u.s.wrap("completing upload to", u.key, err)
		_ = u.Abort()
		return err
	}
	u.done = true
	u.cancel()
	return nil
}

func (u *upload) sortedParts() []types.CompletedPart {
	u.mu.Lock()
	defer u.mu.Unlock()
	parts := append([]types.CompletedPart(nil), u.parts...)
	for i := 1; i < len(parts); i++ {
		for j := i; j > 0 && aws.ToInt32(parts[j].PartNumber) < aws.ToInt32(parts[j-1].PartNumber); j-- {
			parts[j], parts[j-1] = parts[j-1], parts[j]
		}
	}
	return parts
}

// Abort stops part uploads and discards the multipart upload, on a context
// that survives the caller's cancellation.
func (u *upload) Abort() error {
	if u.done {
		return nil
	}
	u.done = true
	u.cancel()
	u.cond.Broadcast()
	u.wg.Wait()
	u.buf = nil
	if u.id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), abortTimeout)
	defer cancel()
	_, err := u.s.api.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(u.s.bucket), Key: aws.String(u.key), UploadId: aws.String(u.id),
	})
	if err != nil {
		return u.s.wrap("aborting upload to", u.key, err)
	}
	return nil
}
