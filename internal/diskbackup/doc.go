// Package diskbackup is the importable whole-disk backup engine: it
// turns a discovered system disk into a server-side backup set
// (one chunked tar payload per LV plus /boot and the ESP, a manifest,
// and a commit that installs a new snapshot).
//
// It was extracted from cmd/altroot (package main, unimportable) so
// that cmd/altclient can run disk policies directly against the same
// engine instead of shelling out to an altroot binary (which would
// drift versions). cmd/altroot's backup command is a thin wrapper
// around this package; its behavior is unchanged.
//
// Scope, deliberately narrow (v1.9.0 engine extraction):
//
//   - Server-mode whole-disk backup only: discovery, planning, the
//     chunked CAS upload with spool precheck, catalog upload,
//     manifest assembly and upload, and the force/new-snapshot commit.
//   - The library never exits the process: discovery failures that
//     used to call run.Die now return errors, so a long-running
//     daemon (altclient) survives them. run.Info/run.Warn output is
//     kept (translated, as in cmd/altroot); the interactive
//     confirmation is the caller's callback (Options.Confirm), and
//     altclient passes Yes=true because a daemon never prompts.
//   - License gating is NOT in this package: it is the caller's job.
//     cmd/altroot gates in its dispatch, cmd/altclient gates once in
//     executePolicy before dispatching (the same producing-operation
//     gate the file-set path uses). The engine assumes the caller
//     already passed the gate.
//
// What stays in cmd/altroot: cloning, restore, the local-directory
// backup mode (it reuses PlanUnits/BuildManifest from here), and the
// diskSrc/lvClone types. Source/LV mirror those types field for
// field except the clone-target state (newUUID/newLVUUID), which
// discovery never sets; cmd/altroot converts Source to diskSrc when
// it needs the clone types (see convert.go there), covered by a
// full-field round-trip test.
//
// Shared disk helpers that clone/restore still use (DiskOf,
// PartDevPath, Human, ParseLVBytes, the UUID helpers, RootOnLVM,
// ReadGPT, TarAttrFlags, PayloadCacheDir, FreeBytesOf, SwapfileRel)
// live here because discovery needs them; cmd/altroot calls them
// qualified. They are internal-package helpers, not a public API.
package diskbackup
