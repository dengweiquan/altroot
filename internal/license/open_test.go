package license

import "testing"

// Open-source client: authorization is unconditional. There is no
// license file, no evaluation period, and no host binding; every
// operation is authorized. These tests pin that behaviour so a
// future change that reintroduces gating fails loudly.
func TestOpenResolve(t *testing.T) {
	st := Resolve("altroot", "1")
	if st.Mode != ModeOpen {
		t.Fatalf("Resolve mode = %v, want ModeOpen", st.Mode)
	}
	if !st.Perpetual {
		t.Fatalf("Resolve Perpetual = false, want true")
	}
	if st.Expired || st.EvalErr != nil || st.NotStarted {
		t.Fatalf("Resolve = %+v, want no expiry, no error, started", st)
	}
}

func TestOpenResolveReadOnly(t *testing.T) {
	st := ResolveReadOnly("altroot", "1")
	if st.Mode != ModeOpen {
		t.Fatalf("ResolveReadOnly mode = %v, want ModeOpen", st.Mode)
	}
}

func TestOpenGateAllowsEverything(t *testing.T) {
	st := Resolve("altroot", "1")
	for _, op := range []Op{OpProducing, OpNeverBlock} {
		if got := Gate(st, op); got != DecideAllow {
			t.Fatalf("Gate(%v) = %v, want DecideAllow", op, got)
		}
	}
}

func TestMajorOfStillWorks(t *testing.T) {
	if got := MajorOf("1.11.0"); got != "1" {
		t.Fatalf("MajorOf(1.11.0) = %q, want 1", got)
	}
}
