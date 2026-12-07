package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
)

func putManifest(t *testing.T, m *storagetest.Memory, l storage.Layout, id, status string) {
	t.Helper()
	data, err := manifest.Encode(&manifest.Manifest{FormatVersion: 1, SetID: id, Status: status})
	if err != nil {
		t.Fatal(err)
	}
	m.SetObject(l.Key(id, storage.ManifestName), data)
}

func TestFindSets(t *testing.T) {
	t.Parallel()
	m := storagetest.NewMemory()
	l := storage.Layout{Prefix: "pg", Server: "a"}
	putManifest(t, m, l, "2026-12-05T020000Z", manifest.StatusComplete)
	putManifest(t, m, l, "2026-12-06T020000Z", manifest.StatusPartial)
	m.SetObject(l.Key("2026-12-07T020000Z", storage.DatabaseKey("app")), []byte("dump"))
	m.SetObject(l.Key("2026-12-04T020000Z", storage.ManifestName), []byte("{not json"))
	m.SetObject(l.Key("2026-12-03T020000Z", storage.ManifestName), []byte(`{"format_version": 2}`))
	putManifest(t, m, l, "2026-12-02T020000Z", manifest.StatusFailed)
	// A folder left behind by deleted objects is not a set.
	m.AddFolder(l.SetPath("2026-12-01T020000Z"))
	// Another server in the same bucket and prefix.
	putManifest(t, m, storage.Layout{Prefix: "pg", Server: "b"}, "2026-12-08T020000Z", manifest.StatusComplete)

	sets, err := storage.FindSets(context.Background(), m, l)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range sets {
		got = append(got, s.ID+"="+s.Status)
	}
	want := []string{
		"2026-12-07T020000Z=incomplete",
		"2026-12-06T020000Z=partial",
		"2026-12-05T020000Z=complete",
		"2026-12-04T020000Z=unreadable",
		"2026-12-03T020000Z=unreadable",
		"2026-12-02T020000Z=failed",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("sets:\n got %v\nwant %v", got, want)
	}
	if sets[0].Restorable() || !sets[1].Restorable() || !sets[2].Restorable() || sets[3].Restorable() || sets[5].Restorable() {
		t.Error("Restorable misclassifies")
	}
	if !strings.Contains(sets[4].Err.Error(), "format_version 2") {
		t.Errorf("newer-format error = %v", sets[4].Err)
	}

	latest, ok := storage.LatestComplete(sets)
	if !ok || latest.ID != "2026-12-05T020000Z" {
		t.Errorf("latest complete = %v, %v; want the older complete set behind the newer partial one", latest.ID, ok)
	}
}

func TestFindSetsEmpty(t *testing.T) {
	t.Parallel()
	sets, err := storage.FindSets(context.Background(), storagetest.NewMemory(), storage.Layout{Server: "none"})
	if err != nil {
		t.Fatalf("error = %v, want none", err)
	}
	if len(sets) != 0 {
		t.Errorf("sets = %v", sets)
	}
	if _, ok := storage.LatestComplete(sets); ok {
		t.Error("latest complete found in an empty listing")
	}
}
