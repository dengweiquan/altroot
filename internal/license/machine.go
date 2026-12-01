package license

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Host identity by hardware anchor set.
//
// A host is identified by the hardware it is, not by a file on
// its system disk and not by its IP address: a random secret
// stored in /etc/altroot/machine-id is clonable (a clone disk
// carries it along), and a single disk serial or MAC address is
// too fragile (disks and NICs get replaced). So a license binds
// to a SET of anchors — the SMBIOS system UUID, the mainboard
// serial, every disk serial, and every NIC MAC address — and
// verification applies a tolerance rule (see MatchAnchors):
//
//   - the SMBIOS UUID matches, or
//   - at least two other anchors still match.
//
// That keeps the authorization across a disk swap, a NIC
// replacement, a mainboard repair that keeps the disks and NICs,
// and booting the same host from its clone disk (same hardware,
// so the same anchors), while the same license file copied to
// another machine matches nothing and is refused. There is no
// grace period and no mismatch marker: the tolerance rule is the
// only slack, and it is evaluated on every run. Nothing about
// identity is ever written to disk: anchors are read from sysfs
// on each check, so reinstalling the system or replacing the
// system disk cannot mint a fresh identity on its own — the
// license file itself is what the operator restores or rebinds.
//
// Anchor values are not secrets (they are visible in sysfs), so
// carrying them in the signed license file is safe: the
// signature is what prevents forgery, and a forged anchor set
// cannot be re-signed without the licensor's private key.

// ErrNoAnchor reports that no hardware anchor could be found, so
// no meaningful host identity can be computed.
var ErrNoAnchor = errors.New("no hardware anchor available (no SMBIOS UUID, board serial, disk serial, or NIC MAC)")

// Anchors is the collected hardware identity of a machine.
type Anchors struct {
	UUID  string   `json:"uuid,omitempty"`
	Board string   `json:"board,omitempty"`
	Disks []string `json:"disks,omitempty"`
	MACs  []string `json:"macs,omitempty"`
}

// Count returns how many anchor values are present.
func (a Anchors) Count() int {
	return len(a.Disks) + len(a.MACs) + boolCount(a.UUID != "") + boolCount(a.Board != "")
}

func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

// sysRoot resolves the sysfs root for anchor reads: "" means the
// real /sys; tests point it at a fabricated tree.
func sysRootOr(sysRoot string) string {
	if sysRoot == "" {
		return "/sys"
	}
	return sysRoot
}

// placeholder reports whether a DMI string value carries no
// identity (empty, "None", all-zero, all-F).
func placeholder(v string) bool {
	norm := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(v)))
	return norm == "" || norm == "none" || strings.Trim(norm, "0") == "" || strings.Trim(norm, "f") == ""
}

// dmiValue reads one DMI sysfs value, skipping placeholders.
func dmiValue(sysRoot, name string) string {
	data, err := os.ReadFile(filepath.Join(sysRootOr(sysRoot), "class", "dmi", "id", name))
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(data))
	if placeholder(v) {
		return ""
	}
	return v
}

// smbiosUUID reads the SMBIOS system UUID.
func smbiosUUID(sysRoot string) string {
	return dmiValue(sysRoot, "product_uuid")
}

// boardSerial reads the mainboard serial number.
func boardSerial(sysRoot string) string {
	return dmiValue(sysRoot, "board_serial")
}

// allMACs returns every non-loopback interface's MAC address
// (sorted, deduplicated, lowercased), skipping empty and
// all-zero values. Virtual interfaces are included: matching is
// subset-based (license anchors present on this host), so extra
// live MACs never hurt and stale ones simply stop counting.
func allMACs(sysRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(sysRootOr(sysRoot), "class", "net"))
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	macs := []string{}
	for _, e := range entries {
		if e.Name() == "lo" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sysRootOr(sysRoot), "class", "net", e.Name(), "address"))
		if err != nil {
			continue
		}
		v := strings.ToLower(strings.TrimSpace(string(data)))
		if v == "" || v == "00:00:00:00:00:00" || seen[v] {
			continue
		}
		seen[v] = true
		macs = append(macs, v)
	}
	sort.Strings(macs)
	return macs
}

// diskSerials returns every disk serial visible in sysfs (sorted,
// deduplicated). Each /sys/class/block entry is tried via its
// device/serial link; whole disks, partitions (whose device link
// resolves to the parent disk), and device-mapper slaves all
// converge on their physical disk's serial, and deduplication
// collapses them. Entries without a serial (loop, ram, and other
// virtual devices) are skipped.
func diskSerials(sysRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(sysRootOr(sysRoot), "class", "block"))
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	serials := []string{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(sysRootOr(sysRoot), "class", "block", e.Name(), "device", "serial"))
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(data))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		serials = append(serials, v)
	}
	sort.Strings(serials)
	return serials
}

// CollectAnchors gathers the hardware anchors from a sysfs tree
// ("" means the live system paths).
func CollectAnchors(sysRoot string) Anchors {
	return Anchors{
		UUID:  smbiosUUID(sysRoot),
		Board: boardSerial(sysRoot),
		Disks: diskSerials(sysRoot),
		MACs:  allMACs(sysRoot),
	}
}

// Binding is the outcome of the host-anchor check for one license.
// It is only meaningful when Bound is true.
type Binding struct {
	Bound bool // license carries at least one anchor (Parse guarantees this)
	Match bool // this host satisfies the tolerance rule
	// UUIDMatch reports that the SMBIOS UUID matched: the strong
	// path. When Match is true without UUIDMatch, the host was
	// accepted on the two-anchor rule alone (Degraded), unless
	// the license names no UUID at all (see LicHasUUID).
	UUIDMatch bool
	// LicHasUUID reports that the license names a UUID. A
	// license naming no UUID (a single-anchor host's license)
	// can never be degraded: there is no UUID to rebind to.
	LicHasUUID bool
	// MatchedKinds lists which anchor kinds matched, each at most
	// once, for display ("uuid", "board", "disk", "mac").
	MatchedKinds []string
	// MatchedCount is the total number of license anchors found
	// on this host.
	MatchedCount int
	// NoLiveAnchors reports that this host yielded no anchor at
	// all (no readable sysfs identity): a mismatch with a
	// distinct cause, worth a distinct message.
	NoLiveAnchors bool
}

// Degraded reports that the host matched while the license names
// a UUID that did not match: the authorization still holds, but
// the operator should rebind at the next renewal (the UUID is
// what a mainboard replacement changes). A license naming no
// UUID is never degraded.
func (b Binding) Degraded() bool {
	return b.Match && b.LicHasUUID && !b.UUIDMatch
}

// MatchAnchors applies the tolerance rule: the license's anchors
// against this host's live anchors. A matching UUID is enough on
// its own; otherwise at least two anchors must still be present.
// A license naming exactly one anchor (a host without a UUID has
// only its MAC, or a single disk/board, to bind to) matches when
// that anchor matches: refusing it outright would leave
// single-anchor hosts unlicensable. Matching is subset-based:
// only license anchors found on this host count, so hardware
// churn that adds new devices never breaks a match, and a
// license copied to another machine matches nothing.
func MatchAnchors(lic, live Anchors) Binding {
	lic = normalizeAnchors(lic)
	live = normalizeAnchors(live)
	b := Binding{Bound: lic.Count() > 0, LicHasUUID: lic.UUID != "", NoLiveAnchors: live.Count() == 0}
	if !b.Bound {
		return b
	}
	liveDisks := map[string]bool{}
	for _, d := range live.Disks {
		liveDisks[d] = true
	}
	liveMACs := map[string]bool{}
	for _, m := range live.MACs {
		liveMACs[m] = true
	}
	add := func(kind string) {
		for _, k := range b.MatchedKinds {
			if k == kind {
				return
			}
		}
		b.MatchedKinds = append(b.MatchedKinds, kind)
	}
	if lic.UUID != "" && live.UUID != "" && lic.UUID == live.UUID {
		b.UUIDMatch = true
		b.MatchedCount++
		add("uuid")
	}
	if lic.Board != "" && live.Board != "" && lic.Board == live.Board {
		b.MatchedCount++
		add("board")
	}
	for _, d := range lic.Disks {
		if liveDisks[d] {
			b.MatchedCount++
			add("disk")
		}
	}
	for _, m := range lic.MACs {
		if liveMACs[m] {
			b.MatchedCount++
			add("mac")
		}
	}
	b.Match = b.UUIDMatch || b.MatchedCount >= 2 ||
		(lic.Count() == 1 && b.MatchedCount == 1)
	return b
}

// collectAnchorsFunc is the anchor source bindingAt uses. Production
// code always reads the live sysfs tree; tests override it to drive
// match/mismatch outcomes without depending on the host's hardware.
// Anchor reads are never redirectable by operators: this variable
// is package-private and only tests assign it.
var collectAnchorsFunc = CollectAnchors

// bindingAt evaluates the host binding for a license against the
// live hardware. It reads sysfs and writes nothing.
func bindingAt(lic *License) Binding {
	if lic == nil {
		return Binding{}
	}
	return MatchAnchors(lic.Anchors, collectAnchorsFunc(""))
}

// HostID returns a stable server-side identifier for this host:
// the hex SHA-256 of the canonical anchor set (UUID, board,
// sorted disk serials, sorted MACs, one per line). It is what a
// client reports to altserver for the suspected-clone flag: the
// same anchor set from two client identities flags a suspected
// clone. It reads sysfs and writes nothing, and it fails when
// no anchor is available.
func HostID() (string, error) {
	a := normalizeAnchors(collectAnchorsFunc(""))
	if a.Count() == 0 {
		return "", ErrNoAnchor
	}
	parts := []string{a.UUID, a.Board}
	parts = append(parts, a.Disks...)
	parts = append(parts, a.MACs...)
	h := sha256.New()
	h.Write([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(h.Sum(nil)), nil
}
