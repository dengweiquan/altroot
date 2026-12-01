package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func writeVerified(t *testing.T, dir, name, content string) FileInfo {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	sum, size, err := HashFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return FileInfo{Name: name, Kind: "boot", SHA256: sum, SizeBytes: size}
}

func TestVerifyPayloads(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Files: []FileInfo{
		writeVerified(t, dir, "boot.tar.gz", "boot-bytes"),
		writeVerified(t, dir, "esp.tar.gz", "esp-bytes"),
	}}
	if err := VerifyPayloads(dir, m); err != nil {
		t.Fatalf("clean payloads rejected: %v", err)
	}
	// Corrupt one payload (same size, different bytes).
	if err := os.WriteFile(filepath.Join(dir, "esp.tar.gz"), []byte("ESP-BYTES"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPayloads(dir, m); err == nil {
		t.Fatal("corrupted payload accepted")
	}
	// Missing payload.
	if err := os.Remove(filepath.Join(dir, "esp.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPayloads(dir, m); err == nil {
		t.Fatal("missing payload accepted")
	}
}
