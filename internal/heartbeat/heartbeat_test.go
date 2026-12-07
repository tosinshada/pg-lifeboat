package heartbeat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const token = "0f3a-secret-token"

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestFailureURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://hc-ping.com/0f3a", "https://hc-ping.com/0f3a/fail"},
		{"https://status.example.com/ping/abc/?source=pgl", "https://status.example.com/ping/abc/fail?source=pgl"},
		{"https://hc-ping.com", "https://hc-ping.com/fail"},
		{"https://h.example/a%2Fb", "https://h.example/a%2Fb/fail"},
	}
	for _, tt := range tests {
		if got := FailureURL(mustURL(t, tt.in)).String(); got != tt.want {
			t.Errorf("FailureURL(%s) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

// server answers with the statuses in order (the last repeats) and records
// the request URIs.
type server struct {
	mu       sync.Mutex
	statuses []int
	uris     []string
	agents   []string
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uris = append(s.uris, r.Method+" "+r.URL.RequestURI())
	s.agents = append(s.agents, r.UserAgent())
	status := s.statuses[min(len(s.uris)-1, len(s.statuses)-1)]
	w.WriteHeader(status)
}

func start(t *testing.T, statuses ...int) (*server, *Client) {
	t.Helper()
	s := &server{statuses: statuses}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	c := New(mustURL(t, ts.URL+"/ping/"+token+"?x=1"), "1.2.3")
	var slept []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	return s, c
}

func TestSuccessAndFailureRequests(t *testing.T) {
	s, c := start(t, 200)
	if err := c.Report(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := c.Report(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /ping/" + token + "?x=1", "GET /ping/" + token + "/fail?x=1"}
	if strings.Join(s.uris, "|") != strings.Join(want, "|") {
		t.Errorf("requests = %v, want %v", s.uris, want)
	}
	if s.agents[0] != "pg-lifeboat/1.2.3" {
		t.Errorf("User-Agent = %q", s.agents[0])
	}
}

func TestRetriesServerErrors(t *testing.T) {
	s, c := start(t, 503)
	err := c.Report(context.Background(), true)
	if err == nil {
		t.Fatal("Report succeeded")
	}
	if len(s.uris) != 3 {
		t.Errorf("attempts = %d, want 3", len(s.uris))
	}
	if !strings.Contains(err.Error(), "HTTP 503") || strings.Contains(err.Error(), token) {
		t.Errorf("error = %q", err)
	}
}

func TestRetriesTooManyRequestsThenSucceeds(t *testing.T) {
	s, c := start(t, 429, 200)
	if err := c.Report(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if len(s.uris) != 2 {
		t.Errorf("attempts = %d, want 2", len(s.uris))
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	s, c := start(t, 404)
	err := c.Report(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v", err)
	}
	if len(s.uris) != 1 {
		t.Errorf("attempts = %d, want 1", len(s.uris))
	}
}

func TestReportOnce(t *testing.T) {
	s, c := start(t, 503)
	if err := c.ReportOnce(context.Background(), false); err == nil {
		t.Fatal("ReportOnce succeeded")
	}
	if len(s.uris) != 1 {
		t.Errorf("attempts = %d, want 1", len(s.uris))
	}
}

func TestNetworkErrorsNeverContainTheToken(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	addr := ts.URL
	ts.Close() // nothing listens any more

	c := New(mustURL(t, addr+"/ping/"+token), "dev")
	c.Delays = []time.Duration{time.Millisecond}
	err := c.Report(context.Background(), false)
	if err == nil {
		t.Fatal("Report succeeded")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "/ping") {
		t.Errorf("error contains the URL path: %q", err)
	}
	if !strings.Contains(err.Error(), c.Host()) || !strings.Contains(err.Error(), "failure heartbeat") {
		t.Errorf("error = %q, want the host and the kind", err)
	}
}

func TestTimeoutPerAttempt(t *testing.T) {
	block := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	t.Cleanup(func() { close(block); ts.Close() })
	c := New(mustURL(t, ts.URL+"/"+token), "dev")
	c.Timeout = 50 * time.Millisecond
	c.Attempts = 2
	c.Delays = []time.Duration{time.Millisecond}
	start := time.Now()
	err := c.Report(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), token) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
}
