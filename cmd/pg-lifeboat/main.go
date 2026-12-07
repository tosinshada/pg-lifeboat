package main

import (
	"context"
	"os"
	// Embed the time-zone database so PGL_SCHEDULE can be evaluated in any
	// TZ on an image without zoneinfo files.
	_ "time/tzdata"

	"github.com/tosinshada/pg-lifeboat/internal/cli"
)

func main() {
	ctx, stop := cli.NotifyContext(context.Background())
	code := cli.Run(ctx, cli.Options{
		Args:   os.Args[1:],
		Env:    os.LookupEnv,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	stop()
	os.Exit(code)
}
