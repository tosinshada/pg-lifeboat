package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
)

// Set classifications beyond the manifest statuses.
const (
	StatusIncomplete = "incomplete"
	StatusUnreadable = "unreadable"
)

// manifestFetchers is how many manifests are fetched at once.
const manifestFetchers = 8

// maxManifestSize bounds how much of a manifest is read.
const maxManifestSize = 64 << 20

// Set is one stored backup set.
type Set struct {
	ID string
	// Status is complete, partial or failed from the manifest, or
	// incomplete or unreadable.
	Status string
	// Manifest is nil unless the manifest was read.
	Manifest *manifest.Manifest
	// Err says why the set is unreadable.
	Err error
}

// Restorable reports whether the set has a usable manifest whose status
// allows restoring from it.
func (s Set) Restorable() bool {
	return s.Manifest != nil && (s.Status == manifest.StatusComplete || s.Status == manifest.StatusPartial)
}

// SetIDs lists the set identifiers stored for the layout's server, newest
// first.
func SetIDs(ctx context.Context, st Store, l Layout) ([]string, error) {
	ids, err := st.ListPrefixes(ctx, l.ServerPath())
	if err != nil {
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids, nil
}

// FindSets lists the server's sets newest first and classifies each by its
// manifest. A missing manifest makes a set incomplete, one that cannot be
// parsed (or is in a newer format) unreadable; neither stops the listing.
// Other storage errors do. A set folder with no manifest and no objects is
// left out: some S3-compatible servers, SeaweedFS among them, keep a
// folder after every object in it is deleted.
func FindSets(ctx context.Context, st Store, l Layout) ([]Set, error) {
	ids, err := SetIDs(ctx, st, l)
	if err != nil {
		return nil, err
	}
	sets := make([]Set, len(ids))
	empty := make([]bool, len(ids))
	errs := make([]error, len(ids))
	sem := make(chan struct{}, manifestFetchers)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			sets[i], errs[i] = ReadSet(ctx, st, l, id)
			if errs[i] == nil && sets[i].Status == StatusIncomplete {
				var keys []string
				keys, errs[i] = st.ListKeys(ctx, l.SetPath(id))
				empty[i] = errs[i] == nil && len(keys) == 0
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := sets[:0]
	for i, s := range sets {
		if !empty[i] {
			out = append(out, s)
		}
	}
	return out, nil
}

// ReadSet fetches and classifies one set's manifest. Only storage errors
// other than a missing manifest are returned as errors.
func ReadSet(ctx context.Context, st Store, l Layout, id string) (Set, error) {
	set := Set{ID: id}
	data, err := ReadAll(ctx, st, l.Key(id, ManifestName), maxManifestSize)
	switch {
	case errors.Is(err, ErrNotFound):
		set.Status = StatusIncomplete
		return set, nil
	case err != nil:
		return set, err
	}
	m, err := manifest.Decode(id, data)
	if err != nil {
		set.Status = StatusUnreadable
		set.Err = err
		return set, nil
	}
	set.Manifest = m
	set.Status = m.Status
	return set, nil
}

// ReadAll reads a whole object of at most limit bytes.
func ReadAll(ctx context.Context, st Store, key string, limit int64) ([]byte, error) {
	obj, err := st.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = obj.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(obj.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading s3://%s/%s: %w", st.Bucket(), key, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("reading s3://%s/%s: larger than %d bytes", st.Bucket(), key, limit)
	}
	return data, nil
}

// LatestComplete returns the newest complete set, if any. sets must be
// newest first.
func LatestComplete(sets []Set) (Set, bool) {
	for _, s := range sets {
		if s.Status == manifest.StatusComplete && s.Manifest != nil {
			return s, true
		}
	}
	return Set{}, false
}
