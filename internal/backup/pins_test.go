package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMountPinLifecycle(t *testing.T) {
	data := t.TempDir()
	p1 := NewMountPin("sys", "setA", "20261023T010000Z", "/mnt/a", 1234)
	if err := WritePin(data, p1); err != nil {
		t.Fatal(err)
	}
	// A second pin with the same id is refused (O_EXCL).
	if err := WritePin(data, p1); err == nil {
		t.Fatal("duplicate pin id: want error")
	}
	p2 := NewMountPin("fs", "setA", "20261023T020000Z", "/mnt/b", 5678)
	if err := WritePin(data, p2); err != nil {
		t.Fatal(err)
	}
	// IDs are random: two pins differ.
	if p1.ID == p2.ID {
		t.Fatal("pin ids collided")
	}
	pins := ListPins(data)
	if len(pins) != 2 {
		t.Fatalf("pins = %d, want 2", len(pins))
	}
	if got := PinsFor(data, "sys", "setA", "20261023T010000Z"); len(got) != 1 || got[0].ID != p1.ID {
		t.Fatalf("PinsFor sys = %+v", got)
	}
	if got := PinsForSet(data, "fs", "setA"); len(got) != 1 || got[0].ID != p2.ID {
		t.Fatalf("PinsForSet fs = %+v", got)
	}
	if _, ok := FindPin(data, p1.ID); !ok {
		t.Fatal("FindPin missed p1")
	}
	if _, ok := FindPin(data, "nope"); ok {
		t.Fatal("FindPin found a missing pin")
	}
	if err := RemovePin(data, p1.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := FindPin(data, p1.ID); ok {
		t.Fatal("pin survived RemovePin")
	}
	// Removing a missing pin is idempotent (release is
	// safe to retry; the CLI errors earlier, via FindPin).
	if err := RemovePin(data, p1.ID); err != nil {
		t.Fatalf("double remove: %v", err)
	}
	// A corrupt pin file is skipped by ListPins, not fatal.
	if err := os.WriteFile(filepath.Join(data, ".mount-pins", "deadbeef.json"), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if pins := ListPins(data); len(pins) != 1 {
		t.Fatalf("pins after corrupt file = %d, want 1", len(pins))
	}
}
