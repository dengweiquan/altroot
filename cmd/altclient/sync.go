package main

import (
	"encoding/json"
	"net/url"

	"github.com/dengweiquan/altroot/internal/netcli"
)

// syncResponse mirrors the server's GET /v1/client/policies
// response: only policies whose version differs from the
// client's cache, the ids the client caches but the server no
// longer has, and the server's current time.
type syncResponse struct {
	Policies   []cachedPolicy `json:"policies"`
	Deleted    []string       `json:"deleted"`
	ServerTime string         `json:"server_time"`
}

func fetchPolicies(cli *netcli.Client, versions map[string]int) (*syncResponse, error) {
	vb, err := json.Marshal(versions)
	if err != nil {
		return nil, err
	}
	var resp syncResponse
	if err := cli.DoJSON("GET", "/v1/client/policies?versions="+url.QueryEscape(string(vb)), nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// applySync merges a sync response into the local cache and
// returns (added, updated, deleted). Policies the server no
// longer has drop out of the cache, and their last-fired marks
// go with them so a re-created policy with the same id (ids
// are random, so this is hygiene, not a live path) starts clean.
func applySync(st *state, resp *syncResponse) (added, updated, deleted int) {
	byID := map[string]int{}
	for i, p := range st.Policies {
		byID[p.ID] = i
	}
	for _, p := range resp.Policies {
		if i, ok := byID[p.ID]; ok {
			st.Policies[i] = p
			updated++
		} else {
			st.Policies = append(st.Policies, p)
			byID[p.ID] = len(st.Policies) - 1
			added++
		}
	}
	if len(resp.Deleted) > 0 {
		delSet := map[string]bool{}
		for _, id := range resp.Deleted {
			delSet[id] = true
		}
		var kept []cachedPolicy
		for _, p := range st.Policies {
			if delSet[p.ID] {
				deleted++
				delete(st.LastFired, p.ID)
			} else {
				kept = append(kept, p)
			}
		}
		st.Policies = kept
	}
	return added, updated, deleted
}

// syncCycle performs one sync: fetch, merge, then flush the
// pending report queue. A failed fetch keeps the local cache
// untouched (the daemon keeps running cached policies); a
// failed flush keeps the queue for the next cycle.
func syncCycle(cfg *config) (added, updated, deleted, flushed, remaining int, err error) {
	cli, err := dial(cfg)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	st, err := loadState(cfg)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	versions := map[string]int{}
	for _, p := range st.Policies {
		versions[p.ID] = p.Version
	}
	resp, err := fetchPolicies(cli, versions)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	err = mutateState(cfg, func(st *state) error {
		added, updated, deleted = applySync(st, resp)
		return nil
	})
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	flushed, remaining, _ = flushPending(cfg)
	return added, updated, deleted, flushed, remaining, nil
}
