//go:build e2e

package e2e

import (
	"testing"
)

func TestCheckWithStorage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	r := e.run(e.vars(src), "check")
	if r.Code != 0 {
		t.Fatalf("check failed:\n%s", r)
	}
	mustContain(t, "check report", r.Stdout,
		"Storage:\n", "  Bucket:       "+bucket+"\n", "  Path:         s3://"+bucket+"/"+prefix+"/"+serverName+"/\n",
		"  Backup sets:  0\n", "Role passwords:  readable")
}
