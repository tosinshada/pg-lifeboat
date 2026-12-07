package pgserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

func TestParseVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		num, full string
		wantFull  string
		wantMajor int
	}{
		{"140019", "14.19", "14.19", 14},
		{"150014", "15.14 (Debian 15.14-1.pgdg13+1)", "15.14", 15},
		{"160010", "16.10", "16.10", 16},
		{"170012", "17.12", "17.12", 17},
		{"180001", "18.1 (Ubuntu 18.1-1.pgdg24.04+1)", "18.1", 18},
		{"190000", "19beta1", "19beta1", 19},
		{"190003", "19.3", "19.3", 19},
		{"130022", "13.22", "13.22", 13},
		{"200000", "20devel", "20devel", 20},
	}
	for _, tt := range tests {
		v, err := ParseVersion(tt.num, tt.full)
		if err != nil {
			t.Errorf("ParseVersion(%q): %v", tt.num, err)
			continue
		}
		if v.Major != tt.wantMajor || v.Full != tt.wantFull {
			t.Errorf("ParseVersion(%q, %q) = %+v, want major %d full %q", tt.num, tt.full, v, tt.wantMajor, tt.wantFull)
		}
	}
	for _, bad := range []string{"", "abc", "-1", "0"} {
		if _, err := ParseVersion(bad, "x"); err == nil {
			t.Errorf("ParseVersion(%q): expected an error", bad)
		}
	}
}

func TestConnectErrorMapping(t *testing.T) {
	t.Parallel()
	target := Target{Host: "db.example.com", Port: 5433, User: "backup", Password: "s3cr3t"}
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name   string
		ctx    context.Context
		err    error
		want   []string
		reject []string
	}{
		{
			name: "authentication rejected",
			ctx:  live,
			err:  fmt.Errorf("failed to connect: %w", &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "backup"`}),
			want: []string{"db.example.com:5433", `authentication failed for user "backup"`},
		},
		{
			name: "role rejected",
			ctx:  live,
			err:  &pgconn.PgError{Severity: "FATAL", Code: "28000", Message: `no pg_hba.conf entry`},
			want: []string{"db.example.com:5433", `authentication failed for user "backup"`},
		},
		{
			name: "unreachable",
			ctx:  live,
			err:  fmt.Errorf("dial: %w", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}),
			want: []string{"db.example.com:5433", `user "backup"`, syscall.ECONNREFUSED.Error()},
		},
		{
			name: "timed out",
			ctx:  live,
			err:  fmt.Errorf("dial: %w", context.DeadlineExceeded),
			want: []string{"db.example.com:5433", "no response within 30s"},
		},
		{
			name: "interrupted",
			ctx:  cancelled,
			err:  fmt.Errorf("dial: %w", context.Canceled),
			want: []string{"db.example.com:5433", "interrupted"},
		},
		{
			name:   "password scrubbed from causes",
			ctx:    live,
			err:    errors.New("something echoed s3cr3t back"),
			want:   []string{"db.example.com:5433", "[redacted]"},
			reject: []string{"s3cr3t"},
		},
		{
			name: "other server errors keep their message",
			ctx:  live,
			err:  &pgconn.PgError{Severity: "FATAL", Code: "3D000", Message: `database "nope" does not exist`},
			want: []string{"db.example.com:5433", `database "nope" does not exist`, "3D000"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			msg := ConnectError(tt.ctx, tt.err, target, 30*time.Second).Error()
			for _, w := range tt.want {
				if !strings.Contains(msg, w) {
					t.Errorf("error %q does not contain %q", msg, w)
				}
			}
			for _, r := range append(tt.reject, "s3cr3t") {
				if strings.Contains(msg, r) {
					t.Errorf("error %q contains %q", msg, r)
				}
			}
		})
	}
}

// closedPort returns a local TCP port with nothing listening on it.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func loadConn(t *testing.T, url string) config.Connection {
	t.Helper()
	cfg, err := config.Load(func(name string) (string, bool) {
		if name == config.EnvDatabaseURL {
			return url, true
		}
		return "", false
	}, config.ProfileCheck)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Connection
}

func TestConnectUnreachable(t *testing.T) {
	t.Parallel()
	port := closedPort(t)
	conn := loadConn(t, "postgres://backup:s3cr3t@127.0.0.1:"+strconv.Itoa(port)+"/postgres?sslmode=disable")

	start := time.Now()
	_, err := Connect(context.Background(), conn, 5*time.Second)
	if err == nil {
		t.Fatal("expected an error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s, longer than the timeout", elapsed)
	}
	msg := err.Error()
	if want := "127.0.0.1:" + strconv.Itoa(port); !strings.Contains(msg, want) {
		t.Errorf("error %q does not name %s", msg, want)
	}
	if strings.Contains(msg, "s3cr3t") {
		t.Errorf("error %q contains the password", msg)
	}
}

func TestConnectTimesOut(t *testing.T) {
	t.Parallel()
	// A listener that accepts and never answers makes the handshake hang.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	conn := loadConn(t, "postgres://backup:s3cr3t@127.0.0.1:"+strconv.Itoa(port)+"/postgres?sslmode=disable")

	start := time.Now()
	_, err = Connect(context.Background(), conn, 300*time.Millisecond)
	if err == nil {
		t.Fatal("expected an error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s to time out", elapsed)
	}
	if !strings.Contains(err.Error(), "no response within 300ms") {
		t.Errorf("error %q does not report the timeout", err)
	}
}
