// Package heartbeat reports the outcome of a backup run to a monitoring URL
// such as a healthchecks.io check: the URL itself on success, the URL with
// /fail appended on failure.
//
// The URL usually carries a token, so nothing this package returns or logs
// contains more of it than the scheme and host.
package heartbeat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Defaults for a Client.
const (
	DefaultTimeout  = 10 * time.Second
	DefaultAttempts = 3
)

// DefaultDelays are the waits before the second and third attempts.
var DefaultDelays = []time.Duration{1 * time.Second, 2 * time.Second}

// Client sends heartbeats.
type Client struct {
	url *url.URL
	// HTTP sends the requests; nil uses http.DefaultClient.
	HTTP *http.Client
	// UserAgent is sent with every request.
	UserAgent string
	// Timeout bounds each attempt.
	Timeout time.Duration
	// Attempts is the most requests one Report makes.
	Attempts int
	// Delays are the waits between attempts; the last repeats.
	Delays []time.Duration
	// Sleep waits between attempts; nil uses a timer. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// New returns a client for u with the default timeout and retries.
func New(u *url.URL, version string) *Client {
	return &Client{
		url:       u,
		UserAgent: "pg-lifeboat/" + version,
		Timeout:   DefaultTimeout,
		Attempts:  DefaultAttempts,
		Delays:    DefaultDelays,
	}
}

// Host returns the scheme and host of the URL, the only part safe to show.
func (c *Client) Host() string { return c.url.Scheme + "://" + c.url.Host }

// FailureURL returns u with the path segment "fail" appended, keeping the
// query.
func FailureURL(u *url.URL) *url.URL {
	f := *u
	f.Path = strings.TrimSuffix(u.Path, "/") + "/fail"
	if u.RawPath != "" {
		f.RawPath = strings.TrimSuffix(u.RawPath, "/") + "/fail"
	}
	return &f
}

// Report sends a success (ok) or failure heartbeat, retrying network errors,
// 429 and 5xx answers. The error, if any, names only the scheme and host.
func (c *Client) Report(ctx context.Context, ok bool) error {
	return c.report(ctx, ok, max(c.Attempts, 1))
}

// ReportOnce sends one heartbeat without retrying, for use after an
// interrupt when little time is left.
func (c *Client) ReportOnce(ctx context.Context, ok bool) error {
	return c.report(ctx, ok, 1)
}

func (c *Client) report(ctx context.Context, ok bool, attempts int) error {
	target := c.url
	kind := "success"
	if !ok {
		target = FailureURL(c.url)
		kind = "failure"
	}
	var last error
	for i := range attempts {
		if i > 0 {
			if err := c.sleep(ctx, c.delay(i-1)); err != nil {
				break
			}
		}
		retry, err := c.send(ctx, target)
		if err == nil {
			return nil
		}
		last = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return &Error{Host: c.Host(), Kind: kind, Err: last}
}

func (c *Client) delay(i int) time.Duration {
	if len(c.Delays) == 0 {
		return 0
	}
	return c.Delays[min(i, len(c.Delays)-1)]
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// send makes one request and reports whether a failure may be retried.
func (c *Client) send(ctx context.Context, target *url.URL) (bool, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return false, errors.New("cannot build the request")
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return true, stripURL(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return false, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return true, fmt.Errorf("HTTP %d", resp.StatusCode)
	default:
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
}

// stripURL drops the *url.Error wrapper, whose message contains the full
// URL, keeping the cause.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return errors.New("timed out")
		}
		return ue.Err
	}
	return err
}

// Error is a heartbeat that could not be delivered.
type Error struct {
	Host string
	Kind string
	Err  error
}

func (e *Error) Error() string {
	return fmt.Sprintf("sending the %s heartbeat to %s: %v", e.Kind, e.Host, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }
