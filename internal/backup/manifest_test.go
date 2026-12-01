package backup

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	for _, s := range []string{"web01", "a", "host-20261020-183000", "a.b_c-d", "A1"} {
		if !ValidName(s) {
			t.Errorf("ValidName(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "-x", ".x", "..", "a..b", "a/b", "a b", "a\\b", "../etc"} {
		if ValidName(s) {
			t.Errorf("ValidName(%q) = true, want false", s)
		}
	}
}

func TestValidFileName(t *testing.T) {
	for _, s := range []string{"lv-root.tar.gz", "boot.tar.gz", "esp.tar.gz"} {
		if !ValidFileName(s) {
			t.Errorf("ValidFileName(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "../x", "a/b", "-x", "a..b"} {
		if ValidFileName(s) {
			t.Errorf("ValidFileName(%q) = true, want false", s)
		}
	}
}

func validManifest() *Manifest {
	return &Manifest{
		Format: FormatVersion, Name: "web01", BootMode: "uefi", SourceVG: "vg0",
		LVs: []LVInfo{{Name: "root"}},
		Files: []FileInfo{{
			Name: "lv-root.tar.gz", Kind: "lv", LV: "root",
			SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			SizeBytes: 10,
		}},
	}
}

func TestValidate(t *testing.T) {
	if err := validManifest().Validate(); err != nil {
		t.Errorf("valid manifest rejected: %v", err)
	}
	bad := *validManifest()
	bad.Format = 99
	if err := bad.Validate(); err == nil {
		t.Error("format 99 accepted")
	}
	bad = *validManifest()
	bad.Files[0].SHA256 = "zz"
	if err := bad.Validate(); err == nil {
		t.Error("bad sha256 accepted")
	}
	bad = *validManifest()
	bad.Files[0].LV = "nonexistent"
	if err := bad.Validate(); err == nil {
		t.Error("undeclared LV reference accepted")
	}
	bad = *validManifest()
	bad.Files = append(bad.Files, bad.Files[0])
	if err := bad.Validate(); err == nil {
		t.Error("duplicate payload name accepted")
	}
}

func partitionsManifest() *Manifest {
	return &Manifest{
		Format: FormatVersion, Name: "plain1", BootMode: "uefi",
		Layout: LayoutPartitions, SourceDisk: "/dev/vda",
		BootInRoot: true, EspPart: 1,
		LVs: []LVInfo{
			{Name: "p2", FSType: "ext4", Mount: "/", SizeBytes: 20 << 30, UsedBytes: 6 << 30, UUID: "aaaa"},
			{Name: "p3", FSType: "swap", Swap: true, SizeBytes: 2 << 30, UUID: "cccc"},
		},
		Files: []FileInfo{{
			Name: "lv-p2.tar.gz", Kind: "lv", LV: "p2",
			SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			SizeBytes: 10,
		}},
	}
}

// A partitions-layout manifest has no VG but must validate; the
// source disk takes over as the required identity field.
func TestValidatePartitionsLayout(t *testing.T) {
	m := partitionsManifest()
	if m.LayoutKind() != LayoutPartitions {
		t.Fatalf("LayoutKind = %q, want %q", m.LayoutKind(), LayoutPartitions)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("partitions manifest rejected: %v", err)
	}
	bad := *partitionsManifest()
	bad.Layout = "bogus"
	if err := bad.Validate(); err == nil {
		t.Error("bogus layout accepted")
	}
	bad = *partitionsManifest()
	bad.SourceDisk = ""
	if err := bad.Validate(); err == nil {
		t.Error("partitions manifest without source_disk accepted")
	}
	bad = *partitionsManifest()
	bad.Files[0].LV = "p9"
	if err := bad.Validate(); err == nil {
		t.Error("payload referencing an undeclared partition accepted")
	}
	// An LVM manifest still requires its VG.
	bad2 := *validManifest()
	bad2.SourceVG = ""
	if err := bad2.Validate(); err == nil {
		t.Error("LVM manifest without source_vg accepted")
	}
}

// The new layout fields survive a JSON round trip, and a manifest
// written before they existed (no "layout" key at all) still
// decodes and reads as an LVM backup.
func TestLayoutJSONCompat(t *testing.T) {
	m := partitionsManifest()
	m.SwapfilePath, m.SwapfileSize = "/swapfile", 1<<30
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back Manifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Layout != LayoutPartitions || !back.BootInRoot || back.EspPart != 1 ||
		back.SwapfilePath != "/swapfile" || back.SwapfileSize != 1<<30 {
		t.Errorf("round trip lost layout fields: %+v", back)
	}
	if err := back.Validate(); err != nil {
		t.Errorf("round-tripped manifest rejected: %v", err)
	}

	legacy := []byte(`{"format":1,"name":"old1","boot_mode":"bios","source_vg":"vg0",` +
		`"lvs":[{"name":"root"}],"files":[]}`)
	var old Manifest
	if err := json.Unmarshal(legacy, &old); err != nil {
		t.Fatal(err)
	}
	if old.LayoutKind() != LayoutLVM {
		t.Errorf("legacy manifest LayoutKind = %q, want %q", old.LayoutKind(), LayoutLVM)
	}
	if err := old.Validate(); err != nil {
		t.Errorf("legacy manifest rejected: %v", err)
	}
}

// Chunked payloads (server-mode whole-disk sets, phase 2): the
// FileInfo's SHA256/SizeBytes describe the raw tar stream and the
// chunk sizes must add up to it.
func TestValidateChunkedFiles(t *testing.T) {
	base := func() Manifest {
		return Manifest{
			Format: FormatVersion, Name: "h1", BootMode: "uefi", SourceVG: "vg0",
			LVs: []LVInfo{{Name: "root", FSType: "ext4", Mount: "/"}},
			Files: []FileInfo{{
				Name: "lv-root.tar.gz", Kind: "lv", LV: "root",
				SHA256: strings.Repeat("a", 64), SizeBytes: 100,
				Chunks: []ChunkRef{
					{Hash: strings.Repeat("b", 64), Size: 60, StoredSize: 30, Compressed: true},
					{Hash: strings.Repeat("c", 64), Size: 40, StoredSize: 22, Compressed: true},
				},
			}},
		}
	}
	bm := base()
	if err := bm.Validate(); err != nil {
		t.Fatalf("合法块化清单被拒: %v", err)
	}
	if got := bm.StoredTotal(); got != 52 {
		t.Fatalf("StoredTotal = %d, want 52", got)
	}
	if got := bm.TotalSize(); got != 100 {
		t.Fatalf("TotalSize = %d, want 100（流逻辑字节）", got)
	}
	mut := func(name string, f func(*Manifest)) {
		m := base()
		f(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: 期望校验失败", name)
		}
	}
	mut("块大小合计与流大小不符", func(m *Manifest) { m.Files[0].Chunks[1].Size = 41 })
	mut("块存储大小为零", func(m *Manifest) { m.Files[0].Chunks[0].StoredSize = 0 })
	mut("块哈希非法", func(m *Manifest) { m.Files[0].Chunks[0].Hash = "zz" })
	mut("块超过 MaxSize", func(m *Manifest) {
		m.Files[0].Chunks[0].Size = 3 << 20
		m.Files[0].SizeBytes = 3<<20 + 40
	})
	// A repeated chunk counts once in StoredTotal.
	m := base()
	m.Files[0].Chunks[1].Hash = m.Files[0].Chunks[0].Hash
	if got := m.StoredTotal(); got != 30 {
		t.Fatalf("重复块 StoredTotal = %d, want 30", got)
	}
}
