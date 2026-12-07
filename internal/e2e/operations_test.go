//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/tests3"
)

func TestBackupWithWriteOnlyCredentials(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	seedApp(t, src)
	vars := e.vars(src)
	vars["AWS_ACCESS_KEY_ID"], vars["AWS_SECRET_ACCESS_KEY"] = tests3.WriterKey, tests3.WriterSecret
	r := e.run(vars, "backup")
	if r.Code != 0 {
		t.Fatalf("backup with write-only credentials:\n%s", r)
	}
	id := setID(t, r)
	keys := strings.Join(e.s3.Keys(t, prefix+"/"), "\n")
	mustContain(t, "bucket", keys, objectKey(id, "app"), objectKey(id, "other"), id+"/manifest.json", id+"/globals.sql.zst")

	// The same credentials cannot list, so list fails with access denied.
	l := e.run(vars, "list")
	if l.Code != 1 {
		t.Errorf("list with write-only credentials:\n%s", l)
	}

	// The manifest can be read and parsed with read access alone.
	out, err := e.s3.Client(t, tests3.ReaderKey, tests3.ReaderSecret).GetObject(context.Background(),
		&s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(prefix + "/" + serverName + "/" + id + "/manifest.json")})
	if err != nil {
		t.Fatalf("reading the manifest with read-only credentials: %v", err)
	}
	data, err := io.ReadAll(out.Body)
	_ = out.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Decode(id, data)
	if err != nil || m.Status != manifest.StatusComplete || len(m.Databases) != 3 {
		t.Errorf("manifest: %+v, %v", m, err)
	}

	// A database created between runs is in the next set.
	src.exec(t, "postgres", `CREATE DATABASE reports`)
	waitForNextSecond()
	r = e.run(vars, "backup")
	if r.Code != 0 {
		t.Fatalf("second backup:\n%s", r)
	}
	next := setID(t, r)
	if keys := strings.Join(e.s3.Keys(t, prefix+"/"+serverName+"/"+next+"/"), "\n"); !strings.Contains(keys, objectKey(next, "reports")) {
		t.Errorf("the second set lacks reports:\n%s", keys)
	}
}

func TestNoSecretsInDebugOutput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	vars := e.vars(src)
	vars["PGL_LOG_LEVEL"] = "debug"
	for _, args := range [][]string{{"check"}, {"backup"}, {"list"}, {"restore", "--databases", "postgres"}} {
		r := e.run(vars, args...)
		if !strings.Contains(r.Stderr, "level=DEBUG") {
			t.Errorf("%v did not log at debug:\n%s", args, r)
		}
		for _, secret := range []string{tests3.AdminSecret, superPassword} {
			if strings.Contains(r.Stdout+r.Stderr, secret) {
				t.Errorf("%v output contains a secret:\n%s", args, r)
			}
		}
	}
}

func TestReadOnlyRootFilesystem(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	seedApp(t, src)
	// Every run of the harness uses --read-only and no volumes.
	if args := strings.Join(e.dockerArgs(nil, runOpts{}, nil), " "); !strings.Contains(args, "--read-only") || strings.Contains(args, "-v ") {
		t.Fatalf("docker arguments %q", args)
	}
	if r := e.run(e.vars(src), "backup"); r.Code != 0 {
		t.Fatalf("backup:\n%s", r)
	}
	r := e.run(e.vars(src), "restore", "--databases", "app", "--rename", "app:app_ro")
	if r.Code != 0 {
		t.Fatalf("restore:\n%s", r)
	}
	compareDatabases(t, src, "app", src, "app_ro")
}

func TestNoPasswordInChildArguments(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	src.exec(t, "postgres", `CREATE DATABASE held`)
	src.exec(t, "held", `CREATE TABLE t (id int)`)

	// Holding an exclusive lock stalls pg_dump, which locks every table it
	// dumps, so the process can be inspected while it runs.
	locker := src.connect(t, "held")
	ctx := context.Background()
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE t IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	name := fmt.Sprintf("pgl-e2e-top-%d", time.Now().UnixNano())
	vars := e.vars(src)
	vars["PGL_DATABASES"] = "held"
	wait := e.start(vars, runOpts{Name: name}, "backup")

	// Every snapshot is checked, including those taken while a process was
	// still starting; polling stops once pg_dump is seen with its full
	// argument list, held by the lock.
	var procs string
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		out, err := runDocker("top", name, "-eo", "pid,args")
		if err == nil {
			if strings.Contains(out, superPassword) {
				t.Errorf("a process argument contains the password:\n%s", out)
			}
			if strings.Contains(out, "/pg_dump --") && strings.Contains(out, "--dbname=") {
				procs = out
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = tx.Rollback(ctx)
	if procs == "" {
		t.Fatal("pg_dump was never seen running with its arguments")
	}
	t.Logf("processes:\n%s", procs)
	if r := wait(); r.Code != 0 {
		t.Errorf("backup after the lock was released:\n%s", r)
	}
}

func TestTerminationDuringDump(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	src.exec(t, "postgres", `CREATE DATABASE big`)
	// About 200 MB of hex text: dumping it spans many upload parts.
	src.exec(t, "big",
		`CREATE TABLE blob (id int, a text, b text, c text)`,
		`INSERT INTO blob SELECT g, md5(g::text), md5((g * 3)::text), md5((g * 7)::text) FROM generate_series(1, 2000000) AS g`,
	)

	name := fmt.Sprintf("pgl-e2e-stop-%d", time.Now().UnixNano())
	vars := e.vars(src)
	vars["PGL_DATABASES"] = "big"
	wait := e.start(vars, runOpts{Name: name}, "backup")

	deadline := time.Now().Add(3 * time.Minute)
	for len(e.s3.PendingUploads(t)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no multipart upload was seen in progress")
		}
		time.Sleep(50 * time.Millisecond)
	}
	docker(t, "stop", "--time", "30", name)
	r := wait()
	if r.Code == 0 {
		t.Fatalf("exit code 0 after termination:\n%s", r)
	}
	mustContain(t, "log", r.Stderr, "interrupted", "database=big")
	for _, k := range e.s3.Keys(t, prefix+"/") {
		if strings.HasSuffix(k, "/manifest.json") {
			t.Errorf("a manifest was written: %s", k)
		}
	}
	if p := e.s3.PendingUploads(t); len(p) != 0 {
		t.Errorf("%d multipart uploads left pending", len(p))
	}
}
