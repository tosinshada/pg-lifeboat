package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// maxDeleteBatch is the most keys one DeleteObjects request may carry.
const maxDeleteBatch = 1000

// maxNamedKeys bounds how many failed keys an error message lists.
const maxNamedKeys = 5

// ListKeys implements Store.
func (s *S3Store) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	in := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)}
	for {
		page, err := s.api.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, s.wrap("listing", prefix, err)
		}
		for _, obj := range page.Contents {
			out = append(out, aws.ToString(obj.Key))
		}
		if !aws.ToBool(page.IsTruncated) || page.NextContinuationToken == nil {
			sort.Strings(out)
			return out, nil
		}
		in.ContinuationToken = page.NextContinuationToken
	}
}

// Delete implements Store. It sends DeleteObjects in batches and falls back
// to one DeleteObject per key when the endpoint does not support the batch
// call.
func (s *S3Store) Delete(ctx context.Context, keys []string) error {
	var failed []KeyError
	for start := 0; start < len(keys); start += maxDeleteBatch {
		batch := keys[start:min(start+maxDeleteBatch, len(keys))]
		if s.singleDeletes.Load() {
			f, err := s.deleteEach(ctx, batch)
			if err != nil {
				return err
			}
			failed = append(failed, f...)
			continue
		}
		f, err := s.deleteBatch(ctx, batch)
		if err != nil && batchUnsupported(err) {
			s.singleDeletes.Store(true)
			f, err = s.deleteEach(ctx, batch)
		} else if err != nil {
			return s.wrap("deleting", batch[0], err)
		}
		if err != nil {
			return err
		}
		failed = append(failed, f...)
	}
	if len(failed) > 0 {
		return &DeleteError{Bucket: s.bucket, Failed: failed}
	}
	return nil
}

func (s *S3Store) deleteBatch(ctx context.Context, keys []string) ([]KeyError, error) {
	ids := make([]types.ObjectIdentifier, len(keys))
	for i, k := range keys {
		ids[i] = types.ObjectIdentifier{Key: aws.String(k)}
	}
	out, err := s.api.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(s.bucket),
		Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return nil, err
	}
	var failed []KeyError
	for _, e := range out.Errors {
		msg := aws.ToString(e.Message)
		if code := aws.ToString(e.Code); code != "" {
			msg = strings.TrimSpace(msg + " (" + code + ")")
		}
		failed = append(failed, KeyError{Key: aws.ToString(e.Key), Reason: msg})
	}
	return failed, nil
}

func (s *S3Store) deleteEach(ctx context.Context, keys []string) ([]KeyError, error) {
	var failed []KeyError
	for _, k := range keys {
		_, err := s.api.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return nil, s.wrap("deleting", k, err)
		}
		failed = append(failed, KeyError{Key: k, Reason: reason(err)})
	}
	return failed, nil
}

// batchUnsupported recognises endpoints that reject DeleteObjects itself,
// typically over the checksum the SDK sends with it.
func batchUnsupported(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NotImplemented", "MissingContentMD5", "InvalidDigest", "BadDigest", "XAmzContentSHA256Mismatch", "InvalidArgument":
			return true
		}
		msg := strings.ToLower(apiErr.ErrorMessage())
		if strings.Contains(msg, "content-md5") || strings.Contains(msg, "checksum") {
			return true
		}
	}
	var respErr interface{ HTTPStatusCode() int }
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotImplemented
}

// reason shortens an SDK error to its message and code.
func reason(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		msg := apiErr.ErrorMessage()
		if msg == "" {
			return apiErr.ErrorCode()
		}
		return msg + " (" + apiErr.ErrorCode() + ")"
	}
	return err.Error()
}

// KeyError is one object that could not be deleted.
type KeyError struct {
	Key    string
	Reason string
}

// DeleteError lists the objects a Delete could not remove.
type DeleteError struct {
	Bucket string
	Failed []KeyError
}

func (e *DeleteError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "deleting from s3://%s: %d object(s) could not be deleted: ", e.Bucket, len(e.Failed))
	for i, f := range e.Failed {
		if i == maxNamedKeys {
			fmt.Fprintf(&b, "; and %d more", len(e.Failed)-maxNamedKeys)
			break
		}
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s: %s", f.Key, f.Reason)
	}
	return b.String()
}
