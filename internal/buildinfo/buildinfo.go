package buildinfo

// Version and Commit are overridden at build time, for example:
//
//	go build -ldflags "-X github.com/tosinshada/pg-lifeboat/internal/buildinfo.Version=1.2.3 \
//	  -X github.com/tosinshada/pg-lifeboat/internal/buildinfo.Commit=abc1234" ./cmd/pg-lifeboat
var (
	// Version is the release version, or "dev" for local builds.
	Version = "dev"
	// Commit is the source commit the binary was built from, or "dev" when unknown.
	Commit = "dev"
)

// String renders the version for display, adding the commit when it is known.
func String() string {
	if Commit == "" || Commit == "dev" || Commit == Version {
		return Version
	}
	return Version + " (commit " + Commit + ")"
}
