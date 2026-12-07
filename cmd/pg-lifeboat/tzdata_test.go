package main

import (
	"testing"
	"time"
)

// TestTimeZonesWithoutZoneinfo checks that zones resolve when ZONEINFO names
// an empty directory; the embedded database covers hosts without zoneinfo
// files, as in the container image.
func TestTimeZonesWithoutZoneinfo(t *testing.T) {
	t.Setenv("ZONEINFO", t.TempDir())
	for _, name := range []string{"America/New_York", "Europe/Berlin", "Asia/Kolkata"} {
		if _, err := time.LoadLocation(name); err != nil {
			t.Errorf("LoadLocation(%q): %v", name, err)
		}
	}
}
