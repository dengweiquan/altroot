package main

import (
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/netcli"
)

// dial connects to the configured altserver with the
// non-interactive rules: PIN from config (or the pinned store),
// assumeYes so a mismatched certificate fails instead of
// prompting — a daemon cannot answer prompts. The local machine
// fingerprint is attached when computable so the server can
// record which machine this identity runs on; when no
// machine-id exists yet (before the first producing operation)
// the code is simply absent — the client is then not covered by
// the suspected-clone flag until its first backup creates one.
// Identity is read-only hardware anchors: nothing is ever written
// for it, so read-only commands report the same id as producing
// ones whenever anchors are readable at all.
func dial(cfg *config) (*netcli.Client, error) {
	cli, err := netcli.Dial(cfg.ServerURL, cfg.Token, cfg.PIN, false, true)
	if err != nil {
		return nil, err
	}
	if id, err := license.HostID(); err == nil {
		cli.MachineCode = id
	}
	return cli, nil
}
