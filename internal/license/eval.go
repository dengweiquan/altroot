package license

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Open-source client: there is no evaluation period and no
// license file. EvalMonths is kept for API compatibility
// only; the resolvers below always return the open status.
func EvalMonths(tool string) int {
	if tool == "altboot" {
		return 12
	}
	return 3
}

// EvalPrimaryPath is the shared first-run stamp file. It lives in
// the unified configuration directory so every tool on the host
// sees the same evaluation start.
const EvalPrimaryPath = "/etc/altroot/eval-start"

// EvalEnv overrides the stamp location outright (mainly for
// tests). When it is set, no fallback is attempted: a single
// explicit path keeps test outcomes deterministic.
const EvalEnv = "ALTROOT_EVAL_START"

// evalStampCandidates returns the stamp paths to try, in order.
// When the override is set, only it is returned.
func evalStampCandidates() []string {
	if v := strings.TrimSpace(os.Getenv(EvalEnv)); v != "" {
		return []string{v}
	}
	paths := []string{EvalPrimaryPath}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".config", "altroot", "eval-start"))
	}
	return paths
}

// loadOrCreateEvalStamp returns the first-run instant recorded in
// path, creating the file (0600, UTC RFC3339) when it does not
// exist yet. A file that already exists is never rewritten: the
// clock moving backwards neither resets nor extends the period.
// The fatal flag distinguishes a corrupt or unreadable stamp
// (fail-closed, do not fall back — a fresh stamp elsewhere would
// hand out a second evaluation period) from a merely unavailable
// location (missing directory, no write permission: the caller
// may try the next candidate).
func loadOrCreateEvalStamp(path string, now time.Time) (time.Time, error, bool) {
	if data, err := os.ReadFile(path); err == nil {
		t, perr := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
		if perr != nil {
			return time.Time{}, fmt.Errorf("cannot parse eval-start file %s: %v", path, perr), true
		}
		return t.UTC(), nil, false
	} else if !errors.Is(err, os.ErrNotExist) {
		return time.Time{}, fmt.Errorf("cannot read eval-start file %s: %v", path, err), true
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return time.Time{}, fmt.Errorf("cannot create eval-start directory %s: %v", filepath.Dir(path), err), false
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			// Lost a race with another first run: read the winner.
			if data, rerr := os.ReadFile(path); rerr == nil {
				if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(string(data))); perr == nil {
					return t.UTC(), nil, false
				}
			}
			return time.Time{}, fmt.Errorf("eval-start file %s exists but cannot be read", path), true
		}
		return time.Time{}, fmt.Errorf("cannot create eval-start file %s: %v", path, err), false
	}
	stamp := now.UTC().Format(time.RFC3339)
	if _, werr := f.WriteString(stamp + "\n"); werr != nil {
		f.Close()
		return time.Time{}, fmt.Errorf("cannot write eval-start file %s: %v", path, werr), true
	}
	if cerr := f.Close(); cerr != nil {
		return time.Time{}, fmt.Errorf("cannot close eval-start file %s: %v", path, cerr), true
	}
	return now.UTC(), nil, false
}

// readEvalStamp reads one stamp file without writing anything.
// A parse failure or an unreadable file is fatal (the same
// anti-reset rule as the ensuring path: a corrupt primary must
// never fall through to a fresh stamp elsewhere); a missing file
// simply reports found=false so the caller can try the next
// candidate.
func readEvalStamp(path string) (time.Time, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("cannot read eval-start file %s: %v", path, err)
	}
	t, perr := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if perr != nil {
		return time.Time{}, false, fmt.Errorf("cannot parse eval-start file %s: %v", path, perr)
	}
	return t.UTC(), true, nil
}

// evalStartRead returns the recorded evaluation start without
// creating anything: (start, true, nil) when a stamp exists,
// (zero, false, nil) when no stamp exists yet (the evaluation
// period has not started), or an error when a stamp is corrupt
// or unreadable (callers fail closed on it).
func evalStartRead() (time.Time, bool, error) {
	for _, path := range evalStampCandidates() {
		t, found, err := readEvalStamp(path)
		if err != nil {
			return time.Time{}, false, err
		}
		if found {
			return t, true, nil
		}
	}
	return time.Time{}, false, nil
}

// EvalStartAt returns the evaluation start instant: the stamp
// file's content, or the current moment recorded when a producing
// operation or server start first ensures it. When every candidate
// location is unavailable, the error is returned and callers must
// fail closed. Read-only callers must use evalStartRead instead:
// this function writes, and must never run on a -V, help,
// read-only, or restore path.
func EvalStartAt(now time.Time) (time.Time, error) {
	var lastErr error
	for _, path := range evalStampCandidates() {
		t, err, fatal := loadOrCreateEvalStamp(path, now)
		if err == nil {
			return t, nil
		}
		lastErr = err
		if fatal {
			return time.Time{}, err
		}
	}
	if lastErr == nil {
		return time.Time{}, errors.New("no eval-start location available")
	}
	return time.Time{}, lastErr
}

// Mode is the runtime authorization mode of the binary. There is
// no build-time edition anymore: the mode follows the license
// state on every run.
type Mode int

const (
	// ModeEval: no usable license; the binary runs as the
	// evaluation edition, timed from its first producing
	// operation or server start.
	ModeEval Mode = iota
	// ModeLicensed: a verified signed license is on disk.
	ModeLicensed
	// ModeOpen: the open-source client. No license file is
	// consulted and no evaluation period exists; every operation
	// is authorized.
	ModeOpen
)

// Status is the resolved authorization state for one tool at one
// moment: the input to Gate and to every display site (-V, the
// server startup log, the console footer), so all three agree.
type Status struct {
	Mode Mode
	// Lic is non-nil whenever a license file parsed (valid or
	// expired); it is nil when no license is usable.
	Lic *License
	// LicState is the underlying license evaluation (missing,
	// malformed, bad signature, valid, expired); diagnostics only.
	LicState State
	// Expires is the YYYY-MM-DD end of the current authorization:
	// the license's expires date in licensed mode, the evaluation
	// end date in evaluation mode. Empty when the evaluation start
	// could not be established.
	Expires string
	// DaysLeft counts whole days from today to Expires (negative
	// once past it); meaningful whenever Expires is set.
	DaysLeft int
	// Expired reports that the authorization end date has passed.
	Expired bool
	// EvalErr is non-nil when the evaluation start could not be
	// established (only possible in evaluation mode). Producing
	// operations fail closed on it; display sites report it.
	EvalErr error
	// NotStarted reports that no evaluation stamp exists yet:
	// the evaluation period has not started. Only the read-only
	// resolver returns this; the ensuring resolver stamps first,
	// so producing paths never see it.
	NotStarted bool
	// Perpetual reports that the authorization is a perpetual
	// license: no expiry, no renewal reminder, no DaysLeft.
	Perpetual bool
	// VersionMismatch reports that a verified license does not
	// cover this binary's major version. The license stays in
	// licensed mode (so displays name it) but authorizes nothing
	// for this binary.
	VersionMismatch bool
	// Binding is the host-anchor check outcome for a licensed
	// mode status. It is zero-valued (Bound false) in evaluation
	// mode.
	Binding Binding
}

// RefusalKind names why a blocked status refuses producing
// operations: "eval-expired", "licensed-expired",
// "eval-unknown" (no trustworthy evaluation start),
// "eval-not-started" (defensive only: producing paths use the
// ensuring resolver, which stamps first and never returns it),
// "version-mismatch" (a verified license that does not cover
// this binary's major version), or "binding-mismatch" (a license
// whose host anchors no longer match this host; there is no
// grace period — the tolerance rule in MatchAnchors is the only
// slack). It returns "" when the status does not block. Callers
// use it only after Gate returns DecideBlock. Expiry outranks
// version, which outranks binding: a dead license is reported as
// expired, whatever else it says.
func (s Status) RefusalKind() string {
	if s.EvalErr != nil {
		return "eval-unknown"
	}
	if s.NotStarted {
		return "eval-not-started"
	}
	if s.Expired {
		if s.Mode == ModeLicensed {
			return "licensed-expired"
		}
		return "eval-expired"
	}
	if s.VersionMismatch {
		return "version-mismatch"
	}
	if s.Binding.Bound && !s.Binding.Match {
		return "binding-mismatch"
	}
	return ""
}

// evalStatusFromStart computes the evaluation-mode status for a
// recorded start instant.
func evalStatusFromStart(tool string, now, start time.Time, licState State) Status {
	exp := start.AddDate(0, EvalMonths(tool), 0)
	expDate := time.Date(exp.Year(), exp.Month(), exp.Day(), 0, 0, 0, 0, time.UTC)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	daysLeft := int(expDate.Sub(today).Hours() / 24)
	return Status{Mode: ModeEval, LicState: licState, Expires: expDate.Format(time.DateOnly), DaysLeft: daysLeft, Expired: daysLeft < 0}
}

// readLicenseEval evaluates the license file at path without
// touching the evaluation stamp: StateMissing when no file
// exists, StateMalformed when it cannot be read.
func readLicenseEval(path, product string, now time.Time) Eval {
	if data, err := os.ReadFile(path); err == nil {
		return EvaluateAt(data, now, product)
	} else if errors.Is(err, os.ErrNotExist) {
		return Eval{State: StateMissing}
	}
	return Eval{State: StateMalformed}
}

// licensedStatus maps a verified license evaluation to its status;
// it returns ok=false for any other state, leaving the caller to
// fall through to evaluation. The binding check reads the live
// anchors and writes nothing, so it is the same for producing and
// display paths. Binding and version coverage apply to valid
// licenses only: an expired license is already dead, and
// reporting its binding or version would only confuse the refusal
// reason. A version-mismatched license stays in licensed mode
// (like an expired one) so displays name it instead of silently
// showing evaluation.
func licensedStatus(ev Eval, major string, now time.Time) (Status, bool) {
	switch ev.State {
	case StateValid:
		st := Status{Mode: ModeLicensed, Lic: ev.Lic, LicState: ev.State, Expires: ev.Lic.Expires, DaysLeft: ev.DaysLeft, Perpetual: ev.Lic.Kind == KindPerpetual}
		if !VersionsCover(ev.Lic.Versions, major) {
			st.VersionMismatch = true
			return st, true
		}
		st.Binding = bindingAt(ev.Lic)
		return st, true
	case StateExpired:
		return Status{Mode: ModeLicensed, Lic: ev.Lic, LicState: ev.State, Expires: ev.Lic.Expires, DaysLeft: ev.DaysLeft, Expired: true}, true
	}
	return Status{}, false
}

// resolveAt is the shared resolver core: path selects the license
// file (client or server), product its expected product, major
// the binary's major version for the coverage check. When ensure
// is true (producing operations and server startup) it stamps the
// evaluation start first; when false (display paths) it never
// writes. A verified license always wins over evaluation; a
// missing, malformed, or wrongly signed license falls back to
// evaluation on the original stamp (installing, losing, or
// breaking a license never re-times the evaluation period).
func resolveAt(path, product, tool, major string, now time.Time, ensure bool) Status {
	// Open-source client: no license file is consulted, no
	// evaluation stamp is written, and every operation is
	// authorized. Parameters are kept for API compatibility with
	// the commercial build.
	return Status{Mode: ModeOpen, Perpetual: true}
}

// ResolveAt resolves the client authorization status for one tool
// at the given moment, ensuring the evaluation stamp exists
// first: this is the resolver for producing operations, the only
// paths allowed to start the evaluation period.
func ResolveAt(tool, major string, now time.Time) Status {
	return resolveAt(Path(), ProductClient, tool, major, now, true)
}

// Resolve resolves the client authorization status for one tool
// at the current time, ensuring the stamp (producing paths only).
func Resolve(tool, major string) Status { return ResolveAt(tool, major, time.Now()) }

// ResolveReadOnlyAt resolves the client authorization status
// without writing anything: the resolver for -V, help, read-only
// queries, restore, and console display. With no usable license
// and no stamp on disk it returns NotStarted instead of starting
// the evaluation period; callers must never feed that status to
// a producing gate (Gate blocks it fail-closed).
func ResolveReadOnlyAt(tool, major string, now time.Time) Status {
	return resolveAt(Path(), ProductClient, tool, major, now, false)
}

// ResolveReadOnly resolves the client authorization status
// without writing anything.
func ResolveReadOnly(tool, major string) Status {
	return ResolveReadOnlyAt(tool, major, time.Now())
}

// ResolveServerAt resolves the altserver authorization status
// (server license file, server product) at the given moment,
// ensuring the evaluation stamp exists first. The server's
// evaluation stamp is the same shared stamp file as the client
// tools'; only the license file and the expected product differ,
// which is what makes the two licenses independent.
func ResolveServerAt(tool, major string, now time.Time) Status {
	return resolveAt(ServerPath(), ProductServer, tool, major, now, true)
}

// ResolveServer resolves the altserver authorization status at
// the current time, ensuring the stamp (server startup and
// mutating API paths only).
func ResolveServer(tool, major string) Status {
	return ResolveServerAt(tool, major, time.Now())
}

// ResolveServerReadOnlyAt resolves the altserver authorization
// status without writing anything.
func ResolveServerReadOnlyAt(tool, major string, now time.Time) Status {
	return resolveAt(ServerPath(), ProductServer, tool, major, now, false)
}

// ResolveServerReadOnly resolves the altserver authorization
// status without writing anything.
func ResolveServerReadOnly(tool, major string) Status {
	return ResolveServerReadOnlyAt(tool, major, time.Now())
}
