package diskbackup

import "testing"

// The layered source boot-mode decision: explicit --boot-mode
// first, then disk evidence, then the running firmware; nothing
// left is undecided (the caller refuses). The no-ESP/no-EF02 GPT
// rows are the former Die scenario, now rescued by the flag or
// the firmware layer.
func TestDecideSrcBios(t *testing.T) {
	none := bootEvidence{runtime: -1}
	cases := []struct {
		name     string
		mode     string
		ev       bootEvidence
		wantBios bool
		wantOK   bool
	}{
		{"flag bios overrides ESP", "bios", bootEvidence{hasESP: true, runtime: 1}, true, true},
		{"flag uefi overrides EF02", "uefi", bootEvidence{hasEF02: true, runtime: 0}, false, true},
		{"auto ESP is UEFI", "auto", bootEvidence{hasESP: true, runtime: 0}, false, true},
		{"auto EF02 is BIOS", "auto", bootEvidence{hasEF02: true, runtime: 1}, true, true},
		{"auto MBR is BIOS", "auto", bootEvidence{mbr: true, runtime: 1}, true, true},
		{"bare GPT rescued by UEFI firmware", "auto", bootEvidence{runtime: 1}, false, true},
		{"bare GPT rescued by BIOS firmware", "auto", bootEvidence{runtime: 0}, true, true},
		{"bare GPT rescued by flag", "uefi", none, false, true},
		{"bare GPT undecided", "auto", none, false, false},
	}
	for _, c := range cases {
		bios, ok := decideSrcBios(c.mode, c.ev)
		if bios != c.wantBios || ok != c.wantOK {
			t.Errorf("%s: decideSrcBios(%q, %+v) = (%v, %v), want (%v, %v)",
				c.name, c.mode, c.ev, bios, ok, c.wantBios, c.wantOK)
		}
	}
}
