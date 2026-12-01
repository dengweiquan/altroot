package backup

import "testing"

func TestNormalizeTarPath(t *testing.T) {
	cases := map[string]string{
		"./etc/passwd":   "etc/passwd",
		"./":             "",
		".":              "",
		"":               "",
		"/etc/passwd":    "etc/passwd",
		"etc/":           "etc",
		"a/./b":          "a/b",
		"../escape":      "",
		"a/../../escape": "",
		"etc//passwd":    "etc/passwd",
	}
	for in, want := range cases {
		if got := NormalizeTarPath(in); got != want {
			t.Errorf("NormalizeTarPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func goodCatalog() Catalog {
	return Catalog{
		Version: CatalogVersion, Payload: "lv-root.tar.gz",
		PayloadFP: "cas:abc", PayloadSize: 4096,
		Entries: []CatalogEntry{
			{Path: "etc", Type: "dir", Mode: 0o755, Mtime: 1700000000, Off: 0, Seq: 1},
			{Path: "etc/passwd", Type: "file", Size: 100, Mode: 0o644, Mtime: 1700000001, Off: 1024, Seq: 2},
			{Path: "etc/link", Type: "symlink", Link: "passwd", Off: 2048, Seq: 3},
		},
	}
}

func TestCatalogValidate(t *testing.T) {
	good := goodCatalog()
	if err := good.Validate(); err != nil {
		t.Fatalf("good catalog rejected: %v", err)
	}
	mutants := map[string]func(*Catalog){
		"bad version":    func(c *Catalog) { c.Version = 99 },
		"bad payload":    func(c *Catalog) { c.Payload = "../evil" },
		"empty fp":       func(c *Catalog) { c.PayloadFP = "" },
		"negative size":  func(c *Catalog) { c.PayloadSize = -1 },
		"unnormalized":   func(c *Catalog) { c.Entries[1].Path = "./etc/passwd" },
		"traversal":      func(c *Catalog) { c.Entries[1].Path = "../etc/passwd" },
		"bad type":       func(c *Catalog) { c.Entries[1].Type = "socket" },
		"negative size2": func(c *Catalog) { c.Entries[1].Size = -5 },
		"seq not increasing": func(c *Catalog) {
			c.Entries[2].Seq = 2
		},
		"off not increasing": func(c *Catalog) {
			c.Entries[2].Off = 1024
		},
		"mixed offsets": func(c *Catalog) {
			c.Entries[2].Off = -1
		},
	}
	for name, mut := range mutants {
		c := goodCatalog()
		mut(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("mutant %q accepted", name)
		}
	}
	// All-unknown offsets (backfilled gzip index) are valid.
	c := goodCatalog()
	for i := range c.Entries {
		c.Entries[i].Off = -1
	}
	if err := c.Validate(); err != nil {
		t.Errorf("all-unknown offsets rejected: %v", err)
	}
	// Duplicate paths are legal: tar streams may repeat a path.
	c = goodCatalog()
	c.Entries = append(c.Entries, CatalogEntry{Path: "etc/passwd", Type: "file", Size: 50, Off: 3072, Seq: 4})
	if err := c.Validate(); err != nil {
		t.Errorf("duplicate path rejected: %v", err)
	}
	// Empty entry list is legal (e.g. archiving an empty dir).
	c = goodCatalog()
	c.Entries = nil
	if err := c.Validate(); err != nil {
		t.Errorf("empty entries rejected: %v", err)
	}
}
