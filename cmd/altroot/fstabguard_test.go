package main

import (
	"strings"
	"testing"
)

// The 172.16.1.57 incident shape: a clone fstab whose /backup
// entry names a filesystem that was not cloned.
func TestScanFstabRisk(t *testing.T) {
	keep := fstabKeep{
		devices: map[string]bool{
			"/dev/mapper/vg00-root": true,
			"/dev/mapper/vg00-swap": true,
			"/dev/vg00/root":        true,
			"/dev/vg00/swap":        true,
		},
		uuids: map[string]bool{
			"3407730b-7e87-43e3-bee0-14681b572f16": true, // new /boot
			"3cb5-1580":                            true, // new ESP (short form irrelevant; case check)
		},
	}
	src := `/dev/mapper/vg00-root / xfs defaults 0 0
UUID=3407730b-7e87-43e3-bee0-14681b572f16 /boot ext4 defaults 0 0
/dev/mapper/vg00-swap swap swap defaults 0 0
UUID=2d882ef7-7579-44c6-93c3-86eeaf2158eb /backup xfs defaults 0 0
/dev/mapper/datavg-data /data xfs defaults 0 0
UUID=2d882ef7-7579-44c6-93c3-86eeaf2158eb /backup-nf xfs defaults,nofail 0 0
server:/share /mnt/nfs nfs defaults 0 0
tmpfs /tmp tmpfs defaults 0 0
LABEL=boot-alt /boot2 xfs defaults 0 0
`
	out, flagged := scanFstabRisk(src, keep, func(l string) bool { return l == "boot-alt" })
	if len(flagged) != 2 {
		t.Fatalf("flagged %d lines, want 2: %v", len(flagged), flagged)
	}
	for _, l := range flagged {
		if !strings.Contains(l, "/backup") && !strings.Contains(l, "/data") {
			t.Fatalf("unexpected flagged line: %q", l)
		}
		if !strings.Contains(out, "# altroot: device not cloned, commented out: "+l) {
			t.Fatalf("flagged line not commented in output: %q", l)
		}
	}
	// Kept lines must survive untouched.
	for _, want := range []string{"/dev/mapper/vg00-root / xfs", "3407730b-7e87", "nofail", "server:/share", "LABEL=boot-alt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("kept content %q missing from output:\n%s", want, out)
		}
	}
}

// PARTUUID remap: a cloned partition's old PARTUUID follows it to
// the target partition's new PARTUUID (both the PARTUUID= form and
// the /dev/disk/by-partuuid/ form, case-insensitively); a PARTUUID
// that was not cloned passes through untouched.
func TestRemapPartUUIDSpec(t *testing.T) {
	m := map[string]string{
		"11111111-2222-3333-4444-555555555555": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"abcdefab-1234-5678-9abc-def012345678": "00000000-1111-2222-3333-444444444444",
	}
	cases := []struct{ in, want string }{
		{"PARTUUID=11111111-2222-3333-4444-555555555555", "PARTUUID=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
		{"PARTUUID=ABCDEFAB-1234-5678-9ABC-DEF012345678", "PARTUUID=00000000-1111-2222-3333-444444444444"}, // uppercase input still hits
		{"/dev/disk/by-partuuid/11111111-2222-3333-4444-555555555555", "/dev/disk/by-partuuid/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
		{"PARTUUID=99999999-8888-7777-6666-555555555555", "PARTUUID=99999999-8888-7777-6666-555555555555"}, // not cloned: miss
		{"UUID=11111111-2222-3333-4444-555555555555", "UUID=11111111-2222-3333-4444-555555555555"},         // fs UUIDs are not PARTUUIDs
		{"/dev/sda4", "/dev/sda4"},
	}
	for _, c := range cases {
		if got := remapPartUUIDSpec(c.in, m); got != c.want {
			t.Errorf("remapPartUUIDSpec(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := remapPartUUIDSpec("PARTUUID=11111111-2222-3333-4444-555555555555", nil); got != "PARTUUID=11111111-2222-3333-4444-555555555555" {
		t.Errorf("nil map must be a no-op, got %q", got)
	}
}

// dm-uuid/dm-name remap (defect D-2): Curtin's by-id references
// embed source VG/LV identity and must follow the clone — the
// full <VG UUID><LV UUID> body, the bare-LV-UUID body, and the
// dm-name form; foreign references stay untouched, and pairs
// that are missing fall back by mountpoint (legacy manifests).
func TestRemapDMSpec(t *testing.T) {
	oldVG := "A" + strings.Repeat("a", 31)
	oldVar := "V" + strings.Repeat("v", 31)
	newVG := "B" + strings.Repeat("b", 31)
	newVar := "W" + strings.Repeat("w", 31)
	dm := &dmRemap{
		srcVGName: "ubuntu-vg", newVGName: "ubuntu-vg-restored",
		srcVGUUID: oldVG, newVGUUID: newVG,
		lvUUID:  map[string]string{oldVar: newVar},
		byMount: map[string]string{"/home": "/dev/ubuntu-vg-restored/home"},
	}
	cases := []struct{ dev, mount, fstype, want string }{
		// Full body: both halves rewritten.
		{dmUUIDPrefix + oldVG + oldVar, "/var", "ext4", dmUUIDPrefix + newVG + newVar},
		// dm-name: only the VG name half moves.
		{dmNamePrefix + "ubuntu--vg-var", "/var", "ext4", dmNamePrefix + "ubuntu--vg--restored-var"},
		// Foreign VG in dm-name form: untouched.
		{dmNamePrefix + "datavg-data", "/data", "ext4", dmNamePrefix + "datavg-data"},
		// Unknown LV UUID at an uncloned mountpoint: untouched
		// (the guard will flag it — that is its job).
		{dmUUIDPrefix + oldVG + "Z" + strings.Repeat("z", 31), "/data", "ext4", dmUUIDPrefix + oldVG + "Z" + strings.Repeat("z", 31)},
		// No UUID pair, but the mountpoint is a cloned LV:
		// mountpoint fallback to the plain device path.
		{dmUUIDPrefix + oldVG + "Z" + strings.Repeat("z", 31), "/home", "ext4", "/dev/ubuntu-vg-restored/home"},
	}
	for _, c := range cases {
		if got := dm.remapSpec(c.dev, c.mount, c.fstype); got != c.want {
			t.Errorf("remapSpec(%q, %q) = %q, want %q", c.dev, c.mount, got, c.want)
		}
	}
	// Bare-LV-UUID body shape.
	dm2 := &dmRemap{lvUUID: map[string]string{oldVar: newVar}}
	if got := dm2.remapSpec(dmUUIDPrefix+oldVar, "/var", "ext4"); got != dmUUIDPrefix+newVar {
		t.Errorf("bare LV body: got %q, want %q", got, dmUUIDPrefix+newVar)
	}
	// Swap fallback: exactly one cloned swap LV.
	dm3 := &dmRemap{lvUUID: map[string]string{}, swapSpec: "/dev/vgswap/swap"}
	if got := dm3.remapSpec(dmUUIDPrefix+oldVG+oldVar, "none", "swap"); got != "/dev/vgswap/swap" {
		t.Errorf("swap fallback: got %q", got)
	}
	// A nil remap is a no-op.
	var nilDM *dmRemap
	if got := nilDM.remapSpec(dmUUIDPrefix+oldVar, "/var", "ext4"); got != dmUUIDPrefix+oldVar {
		t.Errorf("nil dmRemap must be a no-op, got %q", got)
	}
}

// The guard recognises the rewritten by-id forms: a dm-uuid body
// naming a clone LV (under the clone's VG UUID) and a dm-name
// naming a clone LV are kept; source-side bodies and foreign
// dm-names are flagged (defect D-2: the source-side /var line
// was commented out even though /var had been restored).
func TestScanFstabRiskDM(t *testing.T) {
	newVG := "B" + strings.Repeat("b", 31)
	newVar := "W" + strings.Repeat("w", 31)
	oldVG := "A" + strings.Repeat("a", 31)
	oldVar := "V" + strings.Repeat("v", 31)
	keep := fstabKeep{
		devices:   map[string]bool{"/dev/mapper/ubuntu--vg--restored-home": true},
		uuids:     map[string]bool{},
		partuuids: map[string]bool{},
		lvUUIDs:   map[string]bool{newVar: true},
		vgUUID:    newVG,
	}
	src := dmUUIDPrefix + newVG + newVar + " /var ext4 defaults 0 2\n" +
		dmNamePrefix + "ubuntu--vg--restored-home /home ext4 defaults 0 2\n" +
		dmUUIDPrefix + oldVG + oldVar + " /var-old ext4 defaults 0 2\n" +
		dmNamePrefix + "datavg-data /data ext4 defaults 0 2\n"
	_, flagged := scanFstabRisk(src, keep, nil)
	if len(flagged) != 2 {
		t.Fatalf("flagged = %v, want the /var-old and /data lines", flagged)
	}
	for _, l := range flagged {
		if !strings.Contains(l, "/var-old") && !strings.Contains(l, "/data") {
			t.Fatalf("unexpected flagged line: %q", l)
		}
	}
}

// The guard keeps PARTUUID= entries whose (rewritten) PARTUUID is
// one of the clone's partitions and flags the rest.
func TestScanFstabRiskPartUUID(t *testing.T) {
	keep := fstabKeep{
		devices:   map[string]bool{},
		uuids:     map[string]bool{},
		partuuids: map[string]bool{"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee": true},
	}
	src := `PARTUUID=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee /home ext4 defaults 0 2
/dev/disk/by-partuuid/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee /home2 ext4 defaults 0 2
PARTUUID=99999999-8888-7777-6666-555555555555 /data ext4 defaults 0 2
`
	_, flagged := scanFstabRisk(src, keep, nil)
	if len(flagged) != 1 || !strings.Contains(flagged[0], "/data") {
		t.Fatalf("flagged = %v, want only the /data line", flagged)
	}
}
