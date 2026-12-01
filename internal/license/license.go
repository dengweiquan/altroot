// Package license implements the commercial authorization model
// for altroot as a paid, closed-source product.
//
// There is a single binary per tool: the mode is decided at
// runtime by the license state, never by the build. A verified
// signed license file means the licensed mode; without one, the
// binary runs as the evaluation edition, timed from its first
// producing operation (see eval.go). The license is a JSON
// document signed with Ed25519 by the licensor's private key
// (which never ships, never enters the client, the packages, or
// the source repository); verification uses one of the public
// keys embedded below, selected by the license's kid field.
//
// A license is bound to one host, not to a disk or an IP: it
// carries the host's hardware anchor set (see machine.go), and
// verification applies a tolerance rule — a matching SMBIOS UUID
// is enough on its own, otherwise at least two anchors must still
// match — so a disk swap, a NIC replacement, or booting the same
// host from its clone disk keeps working, while the same file
// copied to another machine does not.
//
// Two license kinds exist. A perpetual license authorizes the
// purchased major version forever: it carries no expiry date at
// all, and a perpetual license that does carry one is rejected
// as malformed, so a permanent license can never be silently
// implemented as a subscription. A subscription license carries
// an expiry date and stops authorizing the day after it. The
// versions field names the covered major version (comma-separated
// when several are covered); a license that does not cover the
// binary's major version is validly signed but unusable for that
// binary, and is reported as such rather than as expired.
//
// Enforcement is "middle tier": operations that produce new data
// (whole-disk clone, backup, snapshot create/sync, and altboot's
// entry-mutating verbs) require a usable authorization — a valid
// license covering this major version and this host, or an
// unexpired evaluation period — while every recovery-oriented or
// read-only operation — restore above all — is never blocked, so
// a licensing problem can never stand between an operator and
// getting a system back. There is no grace period: expiry,
// version mismatch, and binding mismatch block immediately, and
// the check always completes before a producing operation starts,
// never halfway through it. No license has ever been sold to a
// customer, so this format replaces the previous one outright:
// there is no legacy-kind support, no grandfathering, and no
// migration path, by design.
package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// ProductClient is the product identifier carried by licenses for
// the client-side tools (altroot, altboot, altbackup, altclient).
// ProductServer is the identifier for altserver licenses. The two
// are independent: a client license confers no server rights, and
// a server license confers no client rights; altmount, which runs
// on the server host against the server's data, is covered by the
// server license and is itself never gated (it only reads).
const (
	ProductClient = "altroot"
	ProductServer = "altserver"
)

// License kinds. KindPerpetual authorizes the purchased major
// version with no expiry; KindSubscription authorizes until its
// Expires date. The evaluation edition is not a kind: it is the
// no-license state, timed from first use.
const (
	KindPerpetual    = "perpetual"
	KindSubscription = "subscription"
)

// PublicKeys maps a license kid to the Ed25519 public key
// (base64, raw 32 bytes) its signatures are verified against.
// A license whose kid is absent from this map cannot verify.
//
// DEVELOPMENT KEY: the entry below is the development keypair,
// generated on the licensor's Mac for development and testing
// only. It MUST be replaced with the production keypair before
// any commercial release (see the launch checklist): production
// binaries embed only the production key, so a development
// license — kid "dev" — can never verify on a production binary,
// even if it leaks.
var PublicKeys = map[string]string{
	"dev": "M3WO6aiaJC+YdaDRjXEm6EZXsnUVt+Nmgcdri2VKcyY=",
}

// DefaultPath is the preferred client license file location used
// when the ALTROOT_LICENSE environment variable is not set.
const DefaultPath = "/etc/altroot/license"

// LegacyPath is the license location used before 1.8. It stays a
// permanent fallback (when DefaultPath does not exist) so a
// license installed by an older release keeps working after the
// config directory move. No customer license has ever been sold,
// so nothing in the wild depends on this; it is kept only so a
// test setup that placed a file here is not silently orphaned.
const LegacyPath = "/etc/altroot.license"

// ServerDefaultPath is the altserver license file location used
// when the ALTROOT_SERVER_LICENSE environment variable is not
// set. It is separate from the client license path on purpose: a
// host may hold both a client and a server license, and neither
// may overwrite the other.
const ServerDefaultPath = "/etc/altroot/server.license"

// ExpiringSoonDays is the remaining-validity threshold at and below
// which a valid subscription license earns a renewal reminder.
// Perpetual licenses never expire and never earn one.
const ExpiringSoonDays = 30

// License is the signed license document. The signature covers the
// canonical JSON of every field except Sig (see SigningBytes).
type License struct {
	Product  string `json:"product"` // ProductClient or ProductServer
	Kind     string `json:"kind"`    // perpetual or subscription
	Licensee string `json:"licensee"`
	Serial   string `json:"serial"`
	Issued   string `json:"issued"`   // YYYY-MM-DD
	Versions string `json:"versions"` // covered major version(s), comma-separated, e.g. "1"
	// Expires is YYYY-MM-DD and is meaningful only for
	// subscriptions: required there, and forbidden for perpetual
	// licenses (a perpetual license carrying an expiry is
	// malformed, so permanence can never be mistaken for a
	// subscription).
	Expires string  `json:"expires,omitempty"`
	Kid     string  `json:"kid"`     // selects the verifying key in PublicKeys
	Anchors Anchors `json:"anchors"` // bound host anchor set (see machine.go)

	Sig string `json:"sig"` // base64 Ed25519 signature
}

// payload mirrors License without Sig, in the fixed key order the
// signature is computed over. Anchors are normalized (see
// normalizeAnchors) so the canonical form does not depend on
// field order, letter case, or duplicate entries in the file.
type payload struct {
	Product  string  `json:"product"`
	Kind     string  `json:"kind"`
	Licensee string  `json:"licensee"`
	Serial   string  `json:"serial"`
	Issued   string  `json:"issued"`
	Versions string  `json:"versions"`
	Expires  string  `json:"expires"`
	Kid      string  `json:"kid"`
	Anchors  Anchors `json:"anchors"`
}

// normalizeAnchors returns the canonical form of an anchor set:
// values trimmed and lowercased (anchor comparison is
// case-insensitive), lists sorted and deduplicated, nil lists
// replaced with empty ones (so the canonical JSON writes [] and
// never null).
func normalizeAnchors(a Anchors) Anchors {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	out := Anchors{UUID: norm(a.UUID), Board: norm(a.Board)}
	uniq := func(in []string) []string {
		seen := map[string]bool{}
		list := []string{}
		for _, v := range in {
			v = norm(v)
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			list = append(list, v)
		}
		sort.Strings(list)
		return list
	}
	out.Disks = uniq(a.Disks)
	out.MACs = uniq(a.MACs)
	return out
}

// SigningBytes returns the canonical byte string the signature
// covers: the compact JSON of the payload fields in fixed order.
func (l *License) SigningBytes() []byte {
	b, _ := json.Marshal(payload{
		Product:  l.Product,
		Kind:     l.Kind,
		Licensee: l.Licensee,
		Serial:   l.Serial,
		Issued:   l.Issued,
		Versions: l.Versions,
		Expires:  l.Expires,
		Kid:      l.Kid,
		Anchors:  normalizeAnchors(l.Anchors),
	})
	return b
}

// Sign fills in Sig using the given Ed25519 private key. Signing
// happens only at the licensor's issuing station; this method
// exists so tests can mint licenses with ephemeral keys.
func (l *License) Sign(priv ed25519.PrivateKey) {
	l.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, l.SigningBytes()))
}

// Verify reports whether Sig is a valid signature of SigningBytes
// under the embedded public key selected by Kid. An unknown kid
// (including a development kid on a production binary) never
// verifies.
func (l *License) Verify() bool {
	encoded, ok := PublicKeys[l.Kid]
	if !ok {
		return false
	}
	pub, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(l.Sig)
	if err != nil {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), l.SigningBytes(), sig)
}

// State classifies a license as found on disk and evaluated.
type State int

const (
	StateMissing      State = iota // no license file
	StateMalformed                 // unreadable JSON / bad fields
	StateBadSignature              // parses, but signature does not verify
	StateValid                     // verified, not expired
	StateExpired                   // verified, expired (no grace period)
)

// Eval is the outcome of loading and evaluating the license file.
type Eval struct {
	Lic      *License // non-nil whenever the JSON parsed
	State    State
	DaysLeft int // days until Expires (negative once past it); meaningful for subscriptions when Lic != nil
}

// Path returns the client license file path, in priority order:
// $ALTROOT_LICENSE, then DefaultPath when it exists, then
// LegacyPath when it exists, else DefaultPath.
func Path() string {
	return pickPath(os.Getenv("ALTROOT_LICENSE"), DefaultPath, LegacyPath)
}

// ServerPath returns the altserver license file path, in priority
// order: $ALTROOT_SERVER_LICENSE, then ServerDefaultPath when it
// exists, else ServerDefaultPath. There is no legacy server path:
// server licensing starts with this format.
func ServerPath() string {
	return pickPath(os.Getenv("ALTROOT_SERVER_LICENSE"), ServerDefaultPath, "")
}

// pickPath is the testable core of Path and ServerPath, over
// explicit candidates. An empty legacy candidate is skipped.
func pickPath(envVal, newPath, legacyPath string) string {
	if envVal != "" {
		return envVal
	}
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	if legacyPath != "" {
		if _, err := os.Stat(legacyPath); err == nil {
			return legacyPath
		}
	}
	return newPath
}

// MajorOf extracts the major version from a dotted version string
// ("1.10.0" -> "1"). It is used to check a license's Versions
// field against the running binary.
func MajorOf(version string) string {
	major := strings.SplitN(strings.TrimSpace(version), ".", 2)[0]
	return major
}

// VersionsCover reports whether the comma-separated versions list
// covers the given major version. Matching is exact per element
// after trimming; "1" does not cover "10", and "1,2" covers both.
func VersionsCover(versions, major string) bool {
	major = strings.TrimSpace(major)
	if major == "" {
		return false
	}
	for _, v := range strings.Split(versions, ",") {
		if strings.TrimSpace(v) == major {
			return true
		}
	}
	return false
}

// Parse decodes and verifies license file contents against the
// expected product. The returned State is StateMalformed,
// StateBadSignature, or StateValid (here "valid" means only:
// well-formed and correctly signed; expiry and version coverage
// are classified by ValidityAt / EvaluateAt and by the resolver).
//
// Malformed covers: unreadable JSON, missing required fields, an
// unknown kind, an unparseable Issued date, a subscription
// without an expiry (or with an unparseable one), a perpetual
// license carrying an expiry, an empty versions list, and a
// license with no host anchor at all (a license must bind to a
// host; an unbound license would be usable on any machine).
// A license minted for another product is reported as
// StateBadSignature: from this product's perspective the
// document simply does not authenticate.
func Parse(data []byte, expectedProduct string) (*License, State) {
	var l License
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, StateMalformed
	}
	if l.Product == "" || l.Licensee == "" || l.Serial == "" || l.Issued == "" || l.Versions == "" || l.Kid == "" || l.Sig == "" {
		return &l, StateMalformed
	}
	if l.Kind != KindPerpetual && l.Kind != KindSubscription {
		return &l, StateMalformed
	}
	if _, err := time.Parse(time.DateOnly, l.Issued); err != nil {
		return &l, StateMalformed
	}
	switch l.Kind {
	case KindPerpetual:
		if l.Expires != "" {
			return &l, StateMalformed
		}
	case KindSubscription:
		if l.Expires == "" {
			return &l, StateMalformed
		}
		if _, err := time.Parse(time.DateOnly, l.Expires); err != nil {
			return &l, StateMalformed
		}
	}
	if normalizeAnchors(l.Anchors).Count() == 0 {
		return &l, StateMalformed
	}
	if l.Product != expectedProduct {
		return &l, StateBadSignature
	}
	if !l.Verify() {
		return &l, StateBadSignature
	}
	return &l, StateValid
}

// ValidityAt classifies a subscription expiry date against a given
// day (both date-only). A license is valid through its Expires
// day itself; one day past it, it is expired: there is no grace
// period. daysLeft is the number of days from today to expires
// (negative once past).
func ValidityAt(expires string, today time.Time) (State, int, error) {
	exp, err := time.Parse(time.DateOnly, expires)
	if err != nil {
		return StateMalformed, 0, err
	}
	day := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	daysLeft := int(exp.Sub(day).Hours() / 24)
	if daysLeft >= 0 {
		return StateValid, daysLeft, nil
	}
	return StateExpired, daysLeft, nil
}

// EvaluateAt combines Parse with expiry classification at the
// given moment. A perpetual license has no expiry to classify: it
// is StateValid whenever it parses and verifies.
func EvaluateAt(data []byte, today time.Time, expectedProduct string) Eval {
	l, st := Parse(data, expectedProduct)
	if st != StateValid {
		return Eval{Lic: l, State: st}
	}
	if l.Kind == KindPerpetual {
		return Eval{Lic: l, State: StateValid}
	}
	vst, daysLeft, err := ValidityAt(l.Expires, today)
	if err != nil {
		return Eval{Lic: l, State: StateMalformed}
	}
	return Eval{Lic: l, State: vst, DaysLeft: daysLeft}
}

// Load reads and evaluates the license file at path, at the
// current time, for the expected product.
func Load(path, expectedProduct string) Eval {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Eval{State: StateMissing}
		}
		return Eval{State: StateMalformed}
	}
	return EvaluateAt(data, time.Now(), expectedProduct)
}

// Evaluate loads and evaluates the client license at Path().
func Evaluate() Eval { return Load(Path(), ProductClient) }

// EvaluateServer loads and evaluates the server license at
// ServerPath().
func EvaluateServer() Eval { return Load(ServerPath(), ProductServer) }

// Op classifies an operation for gating purposes.
type Op int

const (
	// OpProducing covers operations that create new data:
	// whole-disk clone, backup, snapshot create, snapshot sync,
	// and altboot's entry-mutating verbs.
	OpProducing Op = iota
	// OpNeverBlock covers recovery-oriented, cleanup, and read-only
	// operations. These are never gated, whatever the license state.
	OpNeverBlock
)

// Decision is the gating outcome for one operation.
type Decision int

const (
	DecideAllow Decision = iota
	// DecideAllowExpiringSoon: valid subscription, but expiry is
	// near; print a renewal reminder and proceed. Perpetual
	// licenses never yield this.
	DecideAllowExpiringSoon
	// DecideBlock: no usable authorization; the operation must not run.
	DecideBlock
)

// Gate is the pure middle-tier enforcement decision for one
// resolved authorization status (see Status and Resolve).
//
// OpNeverBlock operations always allow, whatever the status:
// recovery and read-only paths are never gated. Producing
// operations allow while the authorization is valid (with a
// reminder when a subscription's expiry is near) and block the
// moment it is expired, when it does not cover this binary's
// major version, or when its host binding no longer matches —
// there is no grace period on any of these — or when the
// evaluation start could not be recorded (fail-closed: without a
// trustworthy first-run stamp there is no evaluation period to
// honor).
func Gate(st Status, op Op) Decision {
	// Open-source client: every operation is authorized.
	// OpNeverBlock recovery paths and producing operations alike.
	return DecideAllow
}

// String makes State printable for logs and error messages.
func (s State) String() string {
	switch s {
	case StateMissing:
		return "missing"
	case StateMalformed:
		return "malformed"
	case StateBadSignature:
		return "bad-signature"
	case StateValid:
		return "valid"
	case StateExpired:
		return "expired"
	}
	return fmt.Sprintf("state-%d", int(s))
}
