//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"

	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/tests3"
)

// Environment variables of the suite.
const (
	imageEnv       = "PGL_TEST_IMAGE"
	majorEnv       = "PGL_TEST_PG_MAJOR"
	targetMajorEnv = "PGL_TEST_PG_TARGET_MAJOR"
	defaultImage   = "pg-lifeboat:dev"
	bucket         = "backups"
	serverName     = "prod-main"
	prefix         = "pg"
)

// superPassword is the postgres password of the server with the given
// alias. Every server has its own, so a restore that changed the target's
// postgres password to the source's would be caught.
func superPassword(alias string) string { return "e2e-" + alias + "-s3cr3t" }

func image() string {
	if v := os.Getenv(imageEnv); v != "" {
		return v
	}
	return defaultImage
}

func majorFrom(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	m, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s=%q is not a number", name, v)
	}
	return m
}

func sourceMajor(t *testing.T) int { return majorFrom(t, majorEnv, pgclient.MaxMajor) }

// env is one test's Docker network with an S3 server.
type env struct {
	t  *testing.T
	nw *testcontainers.DockerNetwork
	s3 tests3.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	nw, err := network.New(ctx)
	if err != nil {
		t.Fatalf("creating a network: %v", err)
	}
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })
	return &env{t: t, nw: nw, s3: tests3.Start(t, bucket, nw)}
}

// pgServer is a PostgreSQL server on the test network.
type pgServer struct {
	Major int
	Alias string
	// Password is the postgres role's password.
	Password string
	host     string
	port     int
}

// startPostgres runs postgres:<major> with the given network alias.
func (e *env) startPostgres(major int, alias string) pgServer {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ctr, err := postgres.Run(ctx, "postgres:"+strconv.Itoa(major),
		postgres.WithUsername("postgres"),
		postgres.WithPassword(superPassword(alias)),
		postgres.WithDatabase("postgres"),
		postgres.BasicWaitStrategies(),
		network.WithNetwork([]string{alias}, e.nw),
	)
	testcontainers.CleanupContainer(e.t, ctr)
	if err != nil {
		e.t.Fatalf("starting postgres:%d: %v", major, err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	if err != nil {
		e.t.Fatal(err)
	}
	return pgServer{Major: major, Alias: alias, Password: superPassword(alias), host: host, port: int(port.Num())}
}

func pgURL(user, password, hostport, db string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: hostport, Path: "/" + db, RawQuery: "sslmode=disable"}
	return u.String()
}

// URL connects from the test process.
func (s pgServer) URL(user, password, db string) string {
	return pgURL(user, password, net.JoinHostPort(s.host, strconv.Itoa(s.port)), db)
}

// NetURL connects from a container on the test network.
func (s pgServer) NetURL(user, password, db string) string {
	return pgURL(user, password, s.Alias+":5432", db)
}

// SuperURL connects as postgres from a container on the network.
func (s pgServer) SuperURL(db string) string { return s.NetURL("postgres", s.Password, db) }

// connect opens a superuser connection to db from the test process.
func (s pgServer) connect(t *testing.T, db string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := pgx.Connect(ctx, s.URL("postgres", s.Password, db))
	if err != nil {
		t.Fatalf("connecting to %s on %s: %v", db, s.Alias, err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

// exec runs statements as the superuser in db.
func (s pgServer) exec(t *testing.T, db string, stmts ...string) {
	t.Helper()
	c := s.connect(t, db)
	for _, stmt := range stmts {
		if _, err := c.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("%s on %s/%s: %v", stmt, s.Alias, db, err)
		}
	}
	_ = c.Close(context.Background())
}

// databases lists the server's non-template databases.
func (s pgServer) databases(t *testing.T) []string {
	t.Helper()
	c := s.connect(t, "postgres")
	rows, err := c.Query(context.Background(), "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func (s pgServer) hasDatabase(t *testing.T, name string) bool {
	t.Helper()
	for _, d := range s.databases(t) {
		if d == name {
			return true
		}
	}
	return false
}

// vars are the image's environment for a server: connection, server name,
// and storage with administrator credentials.
func (e *env) vars(src pgServer) map[string]string {
	return map[string]string{
		"PGL_DATABASE_URL":        src.SuperURL("postgres"),
		"PGL_SERVER_NAME":         serverName,
		"PGL_S3_BUCKET":           bucket,
		"PGL_S3_PREFIX":           prefix,
		"PGL_S3_ENDPOINT":         e.s3.NetworkEndpoint,
		"PGL_S3_REGION":           "us-east-1",
		"PGL_S3_FORCE_PATH_STYLE": "true",
		"AWS_ACCESS_KEY_ID":       tests3.AdminKey,
		"AWS_SECRET_ACCESS_KEY":   tests3.AdminSecret,
	}
}

// result is one run of the image.
type result struct {
	Code   int
	Stdout string
	Stderr string
}

func (r result) String() string {
	return fmt.Sprintf("exit %d\n--- stdout\n%s--- stderr\n%s", r.Code, r.Stdout, r.Stderr)
}

// runOpts adjust a run of the image.
type runOpts struct {
	// Name names the container, for docker top and docker stop.
	Name string
	// Stdin is passed to the container.
	Stdin []byte
	// Entrypoint replaces the image's.
	Entrypoint string
	// Files are host files mounted read-only, keyed by container path.
	Files map[string]string
}

// dockerArgs builds `docker run` arguments: a read-only root filesystem and
// no volumes, as the product requires.
func (e *env) dockerArgs(vars map[string]string, o runOpts, args []string) []string {
	da := []string{"run", "--rm", "--read-only", "--network", e.nw.Name}
	if o.Name != "" {
		da = append(da, "--name", o.Name)
	}
	if o.Stdin != nil {
		da = append(da, "-i")
	}
	if o.Entrypoint != "" {
		da = append(da, "--entrypoint", o.Entrypoint)
	}
	for ctrPath, hostPath := range o.Files {
		da = append(da, "--mount", "type=bind,source="+hostPath+",target="+ctrPath+",readonly")
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		da = append(da, "-e", k+"="+vars[k])
	}
	da = append(da, image())
	return append(da, args...)
}

// run runs the image with vars and args and waits for it.
func (e *env) run(vars map[string]string, args ...string) result {
	e.t.Helper()
	return e.runWith(vars, runOpts{}, args...)
}

func (e *env) runWith(vars map[string]string, o runOpts, args ...string) result {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", e.dockerArgs(vars, o, args)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if o.Stdin != nil {
		cmd.Stdin = bytes.NewReader(o.Stdin)
	}
	err := cmd.Run()
	r := result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		r.Code = exitErr.ExitCode()
	default:
		e.t.Fatalf("docker run: %v", err)
	}
	if r.Code == 125 {
		e.t.Fatalf("docker could not run the image %s:\n%s", image(), r)
	}
	return r
}

// start runs the image in the background; wait returns its result.
func (e *env) start(vars map[string]string, o runOpts, args ...string) (wait func() result) {
	e.t.Helper()
	done := make(chan result, 1)
	cmd := exec.Command("docker", e.dockerArgs(vars, o, args)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("docker run: %v", err)
	}
	go func() {
		err := cmd.Wait()
		r := result{Stdout: stdout.String(), Stderr: stderr.String()}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			r.Code = exitErr.ExitCode()
		} else if err != nil {
			r.Code = -1
			r.Stderr += "\n" + err.Error()
		}
		done <- r
	}()
	e.t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", o.Name).Run() })
	return func() result {
		select {
		case r := <-done:
			return r
		case <-time.After(5 * time.Minute):
			e.t.Fatal("the container did not finish")
			return result{}
		}
	}
}

// docker runs a docker CLI command and returns its output.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// setLine returns the first summary line naming the backup set.
func setID(t *testing.T, r result) string {
	t.Helper()
	for _, line := range strings.Split(r.Stdout, "\n") {
		if rest, ok := strings.CutPrefix(line, "Backup set:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	t.Fatalf("no backup set in the output:\n%s", r)
	return ""
}

// waitForNextSecond keeps two backups from sharing a set identifier.
func waitForNextSecond() {
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(1100 * time.Millisecond)))
}

func mustContain(t *testing.T, what, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, s)
		}
	}
}

// runDocker runs a docker CLI command and returns its output and error.
func runDocker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return string(out), err
}
