package backup

// Mount pins: the snapshot-protection protocol shared by the
// altmount tool and altserver.
//
// A mount pin is a small JSON file in the server data directory
// that says "this snapshot is currently mounted, do not delete
// it". altmount creates the pin after resolving a set name and
// snapshot alias to a fixed snapshot ID and before reading the
// snapshot's manifest, and removes it only after the FUSE
// session has fully ended and every in-flight read has drained
// (a lazy unmount detaches the mountpoint but does NOT end the
// session, so it does not release the pin either).
//
// The pin directory lives at the data root, outside any set, so
// it is invisible to the set scans (which skip dot-prefixed
// entries) and to chunk GC (which only sweeps chunks/). Pins
// survive server restarts by construction — they are plain
// files, and the server re-reads them on every protected
// operation instead of caching them. The server enforces pins
// at every manifest-deletion point: whole-system and file-set
// snapshot deletion, whole-set deletion, retention pruning
// (which skips a pinned snapshot and records the reason), and
// chunk GC (which counts a pinned snapshot's chunks as live).
//
// A pin whose owning process is gone is stale: it is left
// behind when altmount dies without a clean unmount (kill -9,
// host crash). Stale pins are never auto-removed — only an
// operator running `altmount release` (or `altmount pins` to
// list them) may remove one, because only the operator can
// tell a stale pin from a pin whose owner runs on another
// host or under another pid namespace. v1 has no distributed
// leases; the pid recorded here is advisory.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MountPinKind names the set namespace a pin protects.
const (
	PinKindSys = "sys" // whole-system backup set (<data>/<name>)
	PinKindFs  = "fs"  // file set (<data>/filesets/<name>)
)

// MountPin is one pin file's content.
type MountPin struct {
	ID         string `json:"id"`         // random hex, the pin file's base name
	Kind       string `json:"kind"`       // "sys" | "fs"
	Set        string `json:"set"`        // backup set name
	Snapshot   string `json:"snapshot"`   // fixed snapshot ID (never an alias)
	Mountpoint string `json:"mountpoint"` // where the snapshot is mounted
	PID        int    `json:"pid"`        // owning altmount process (advisory)
	CreatedAt  string `json:"created_at"` // RFC3339
}

// PinsDir returns the pin directory under a server data root.
func PinsDir(data string) string {
	return filepath.Join(data, ".mount-pins")
}

// PinPath returns one pin file's path.
func PinPath(data, id string) string {
	return filepath.Join(PinsDir(data), id+".json")
}

// NewMountPin allocates a pin record. The ID is 128 bits of
// crypto/rand, rendered hex; collisions are not expected and
// creation refuses to overwrite an existing file.
func NewMountPin(kind, set, snapshot, mountpoint string, pid int) MountPin {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read from crypto/rand essentially never fails;
		// fall back to time-based uniqueness rather than a
		// zero ID that could collide with another pin.
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (uint(i%8) * 8))
		}
	}
	return MountPin{
		ID:         hex.EncodeToString(b[:]),
		Kind:       kind,
		Set:        set,
		Snapshot:   snapshot,
		Mountpoint: mountpoint,
		PID:        pid,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
}

// Validate checks a pin record's shape (not its liveness).
func (p *MountPin) Validate() error {
	if p.ID == "" || len(p.ID) > 64 {
		return fmt.Errorf("pin ID 不合法")
	}
	for _, c := range p.ID {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return fmt.Errorf("pin ID 不合法: %q", p.ID)
		}
	}
	switch p.Kind {
	case PinKindSys, PinKindFs:
	default:
		return fmt.Errorf("pin 类型不合法: %q", p.Kind)
	}
	if !ValidName(p.Set) {
		return fmt.Errorf("pin 的备份集名不合法: %q", p.Set)
	}
	if !ValidSnapshotID(p.Snapshot) {
		return fmt.Errorf("pin 的快照 ID 不合法: %q", p.Snapshot)
	}
	if p.Mountpoint == "" {
		return fmt.Errorf("pin 缺挂载点")
	}
	return nil
}

// WritePin creates a pin file. It refuses to overwrite an
// existing pin (a random ID collision must surface, never
// silently replace another mount's protection).
func WritePin(data string, pin MountPin) error {
	if err := pin.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(PinsDir(data), 0o755); err != nil {
		return fmt.Errorf("建 pin 目录失败: %v", err)
	}
	dst := PinPath(data, pin.ID)
	raw, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("写 pin 失败: %v", err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(dst)
		return fmt.Errorf("写 pin 失败: %v", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(dst)
		return fmt.Errorf("写 pin 失败: %v", err)
	}
	return nil
}

// ListPins reads every well-formed pin in a data directory,
// sorted by creation time then ID. Malformed files are
// skipped (a corrupt pin file must not break listing or
// enforcement; enforcement only ever acts on valid pins).
func ListPins(data string) []MountPin {
	entries, err := os.ReadDir(PinsDir(data))
	if err != nil {
		return nil
	}
	var out []MountPin
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(PinsDir(data), e.Name()))
		if err != nil {
			continue
		}
		var p MountPin
		if err := json.Unmarshal(raw, &p); err != nil || p.Validate() != nil {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// FindPin returns the pin with the given ID, or false when
// there is none (or it is malformed).
func FindPin(data, id string) (MountPin, bool) {
	raw, err := os.ReadFile(PinPath(data, id))
	if err != nil {
		return MountPin{}, false
	}
	var p MountPin
	if err := json.Unmarshal(raw, &p); err != nil || p.Validate() != nil {
		return MountPin{}, false
	}
	return p, true
}

// RemovePin deletes a pin file. Removing a pin that is already
// gone is a no-op (a concurrent release wins, not an error).
func RemovePin(data, id string) error {
	if err := os.Remove(PinPath(data, id)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删 pin 失败: %v", err)
	}
	return nil
}

// PinsFor returns the pins protecting one snapshot (either set
// namespace may be queried; kind disambiguates same-named sets
// across namespaces).
func PinsFor(data, kind, set, snapshot string) []MountPin {
	var out []MountPin
	for _, p := range ListPins(data) {
		if p.Kind == kind && p.Set == set && p.Snapshot == snapshot {
			out = append(out, p)
		}
	}
	return out
}

// PinsForSet returns the pins protecting any snapshot of a set.
func PinsForSet(data, kind, set string) []MountPin {
	var out []MountPin
	for _, p := range ListPins(data) {
		if p.Kind == kind && p.Set == set {
			out = append(out, p)
		}
	}
	return out
}
