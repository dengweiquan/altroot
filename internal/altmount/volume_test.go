package altmount

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
)

// TestLoadSysVolumesScoped proves a single-volume mount does not
// touch other volumes' indexes. This is the 1.9.0-catalog
// fallout: a --volume boot mount died on lv-root's broken
// catalog because the mount path loaded every volume's index
// before filtering. Fixture: two chunked volumes sharing one
// tiny tar stream; lv-good has a valid catalog, lv-bad has
// unparseable catalog JSON. A scoped load must succeed, the
// unscoped load must fail on lv-bad, and an unknown volume
// must still list what exists.
func TestLoadSysVolumesScoped(t *testing.T) {
	// Tiny tar: etc/ @0, etc/hostname (5B) @512 (data @1024),
	// big (1500B) @1536 (data @2048).
	big := make([]byte, 1500)
	for i := range big {
		big[i] = byte(i % 251)
	}
	arc := buildArchive([]rawEntry{
		{name: "etc/", typ: '5', mode: 0755, mtime: 1700000000},
		{name: "etc/hostname", typ: '0', mode: 0644, uid: 1000, gid: 1000, size: 5, mtime: 1700000100, data: []byte("host\n")},
		{name: "big", typ: '0', mode: 0644, size: 1500, mtime: 1700000200, data: big},
	})
	data := t.TempDir()
	var refs []backup.ChunkRef
	for off := 0; off < len(arc); off += 1024 {
		end := off + 1024
		if end > len(arc) {
			end = len(arc)
		}
		refs = append(refs, writeChunk(t, data, "global", arc[off:end], false))
	}
	snapDir := filepath.Join(data, "testset", "snapshots", "snap1")
	catDir := filepath.Join(snapDir, "catalog")
	if err := os.MkdirAll(catDir, 0755); err != nil {
		t.Fatal(err)
	}
	man := &backup.Manifest{
		Format: 1, Name: "testset", Hostname: "testhost",
		Files: []backup.FileInfo{
			{Name: "lv-good.tar.gz", Kind: "lv", LV: "good", SHA256: shaOf(arc), SizeBytes: int64(len(arc)), Chunks: refs},
			{Name: "lv-bad.tar.gz", Kind: "lv", LV: "bad", SHA256: shaOf(arc), SizeBytes: int64(len(arc)), Chunks: refs},
		},
	}
	rawMan, err := json.Marshal(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "manifest.json"), rawMan, 0644); err != nil {
		t.Fatal(err)
	}
	goodCat := &backup.Catalog{
		Version: backup.CatalogVersion, Payload: "lv-good.tar.gz",
		PayloadFP: "cas:" + shaOf(arc), PayloadSize: int64(len(arc)),
		Entries: []backup.CatalogEntry{
			{Path: "etc", Type: "dir", Size: 0, Mode: 0755, Mtime: 1700000000, Off: 0, Seq: 0},
			{Path: "etc/hostname", Type: "file", Size: 5, Mode: 0644, Mtime: 1700000100, Off: 512, Seq: 1},
			{Path: "big", Type: "file", Size: 1500, Mode: 0644, Mtime: 1700000200, Off: 1536, Seq: 2},
		},
	}
	rawCat, err := json.Marshal(goodCat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "lv-good.tar.gz.json"), rawCat, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catDir, "lv-bad.tar.gz.json"), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}

	rs := &ResolvedSet{Kind: "sys", Set: "testset", Snapshot: "snap1"}
	store := NewChunkStore(data)
	cache := NewBlockCache(0, 0)
	m := &Metrics{}
	logf := func(string, ...any) {}

	// Scoped by display name: only lv-good loads; lv-bad's
	// poisoned catalog is never read.
	vols, err := LoadSysVolumes(data, rs, store, cache, m, logf, "lv-good")
	if err != nil {
		t.Fatalf("scoped load: %v", err)
	}
	if len(vols) != 1 || vols[0].Display != "lv-good" || vols[0].Payload != "lv-good.tar.gz" {
		t.Fatalf("scoped load vols = %+v, want single lv-good", vols)
	}
	if len(vols[0].Index.Entries) != 3 {
		t.Fatalf("scoped index entries = %d, want 3", len(vols[0].Index.Entries))
	}
	// Scoped by payload file name: same result.
	vols, err = LoadSysVolumes(data, rs, store, cache, m, logf, "lv-good.tar.gz")
	if err != nil || len(vols) != 1 {
		t.Fatalf("payload-scoped load = (%d vols, %v), want (1, nil)", len(vols), err)
	}
	// Unscoped: the poisoned volume must fail the load.
	_, err = LoadSysVolumes(data, rs, store, cache, m, logf, "")
	if err == nil {
		t.Fatal("unscoped load: want error for lv-bad, got nil")
	}
	var pre *PrepareRequiredError
	if !errors.As(err, &pre) || pre.Volume != "lv-bad.tar.gz" {
		t.Fatalf("unscoped load error = %v, want PrepareRequiredError for lv-bad", err)
	}
	// Unknown volume: the error must still list what exists.
	_, err = LoadSysVolumes(data, rs, store, cache, m, logf, "lv-nope")
	if err == nil || !strings.Contains(err.Error(), "lv-good") || !strings.Contains(err.Error(), "lv-bad") {
		t.Fatalf("unknown-volume error = %v, want available-volume list", err)
	}
}
