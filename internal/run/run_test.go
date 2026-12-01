package run

import (
	"strings"
	"testing"
)

// A failed command's stderr must surface in the returned error.
func TestOutIncludesStderr(t *testing.T) {
	_, err := Out("sh", "-c", "echo marker-stderr-text >&2; exit 3")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "marker-stderr-text") {
		t.Errorf("error does not include stderr: %v", err)
	}
}

func TestOutOK(t *testing.T) {
	out, err := Out("sh", "-c", "echo hello; echo noise >&2")
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello" {
		t.Errorf("out = %q, want hello", out)
	}
}
