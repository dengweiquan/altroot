package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/dengweiquan/altroot/internal/netcli"
)

// postReport posts one execution report and returns the HTTP
// status (0 on transport failure). The caller classifies: 2xx
// accepted; 400/403/404 permanently rejected (bad report —
// requeueing would retry forever); anything else transient
// (server down, 5xx) and worth requeueing.
func postReport(cli *netcli.Client, rep executionReport) (int, error) {
	body, err := json.Marshal(rep)
	if err != nil {
		return 0, err
	}
	req, err := cli.NewRequest(http.MethodPost, "/v1/client/executions", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, nil
}

func reportAccepted(status int) bool { return status >= 200 && status < 300 }

func reportPermanent(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusNotFound
}

// finishExecution records one completed execution locally and
// reports it: an immediate POST on success, otherwise a queue
// entry for the next sync cycle. A permanently rejected report
// is not queued (it would retry forever); the history entry
// keeps Reported=false and the rejection in its detail.
func finishExecution(cfg *config, rec executionRecord, rep executionReport) {
	cli, err := dial(cfg)
	var status int
	if err == nil {
		status, err = postReport(cli, rep)
	}
	_ = mutateState(cfg, func(st *state) error {
		if err == nil && reportAccepted(status) {
			rec.Reported = true
		} else if err == nil && reportPermanent(status) {
			rec.Reported = false
			rec.Detail += "（执行回报被服务器拒绝，HTTP " + strconv.Itoa(status) + "，不再重试）"
		} else {
			rec.Reported = false
			st.Pending = append(st.Pending, pendingReport{Report: rep, QueuedAt: nowRFC3339()})
			if len(st.Pending) > 500 {
				st.Pending = st.Pending[len(st.Pending)-500:]
			}
		}
		st.History = append(st.History, rec)
		if len(st.History) > 200 {
			st.History = st.History[len(st.History)-200:]
		}
		return nil
	})
}

// flushPending retries the queued reports under the state lock,
// so two flushers (daemon tick and a concurrent `run`) cannot
// both post the same report. It returns (flushed, remaining),
// where flushed counts reports removed from the queue —
// accepted ones and permanently rejected ones alike.
// A dial failure leaves the whole queue untouched.
func flushPending(cfg *config) (flushed, remaining int, err error) {
	err = mutateState(cfg, func(st *state) error {
		if len(st.Pending) == 0 {
			return nil
		}
		cli, err := dial(cfg)
		if err != nil {
			remaining = len(st.Pending)
			return nil // keep the queue; the error surfaces via remaining + caller log
		}
		var kept []pendingReport
		for _, p := range st.Pending {
			status, err := postReport(cli, p.Report)
			switch {
			case err == nil && reportAccepted(status):
				flushed++
			case err == nil && reportPermanent(status):
				// Drop: retrying a rejected report is pointless.
				flushed++
			default:
				kept = append(kept, p)
			}
		}
		st.Pending = kept
		remaining = len(kept)
		return nil
	})
	return flushed, remaining, err
}
