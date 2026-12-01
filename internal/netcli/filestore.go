package netcli

// File-set (filestore) API methods: chunk probe/upload/download
// and manifest commit/list/get/delete against /v1/filestore/*.
// The wire protocol is specified in docs/altserver-design.md.

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/dengweiquan/altroot/internal/backup"
)

// probeBatch bounds one probe request's hash count, so a huge
// backup's candidate list still travels in modest requests.
const probeBatch = 10000

// ProbeMissing asks the server which of the given chunk hashes
// are missing from the caller's pool, in batches.
func (c *Client) ProbeMissing(hashes []string) ([]string, error) {
	var missing []string
	for i := 0; i < len(hashes); i += probeBatch {
		end := i + probeBatch
		if end > len(hashes) {
			end = len(hashes)
		}
		var resp struct {
			Missing []string `json:"missing"`
		}
		err := c.DoJSON("POST", "/v1/filestore/probe",
			map[string]any{"hashes": hashes[i:end]}, &resp)
		if err != nil {
			return nil, err
		}
		missing = append(missing, resp.Missing...)
	}
	return missing, nil
}

// PutChunk uploads one chunk's stored form and returns the size
// the server recorded for it in the pool (an already-present
// chunk's recorded size may differ from this upload's, e.g. a
// different gzip level; the server's number is authoritative
// and the commit re-stamps it anyway).
func (c *Client) PutChunk(hash string, stored []byte, compressed bool) (int64, error) {
	req, err := c.NewRequest("PUT", "/v1/filestore/chunks/"+hash, bytes.NewReader(stored))
	if err != nil {
		return 0, err
	}
	if compressed {
		req.Header.Set("X-Chunk-Compressed", "gzip")
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, APIError(resp)
	}
	var r struct {
		StoredSize int64 `json:"stored_size"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return 0, err
	}
	return r.StoredSize, nil
}

// CommitFileset submits a file-set manifest for verification
// and atomic installation on the server.
func (c *Client) CommitFileset(m *backup.FilesetManifest, force bool) error {
	return c.DoJSON("POST", "/v1/filestore/"+m.Name+"/commit",
		map[string]any{"manifest": m, "force": force}, nil)
}

// ListFilesets returns the file sets visible to this token.
func (c *Client) ListFilesets() ([]backup.FilesetSummary, error) {
	var out []backup.FilesetSummary
	if err := c.DoJSON("GET", "/v1/filestore", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetFileset fetches one file set's manifest. intentRestore
// marks the fetch as a restore (the server audits those; plain
// reads are not audited). snapshot, when non-empty, fetches
// that snapshot's manifest instead of the latest (phase 3).
func (c *Client) GetFileset(name string, intentRestore bool, snapshot string) (*backup.FilesetManifest, error) {
	path := "/v1/filestore/" + name
	sep := "?"
	if intentRestore {
		path += "?intent=restore"
		sep = "&"
	}
	if snapshot != "" {
		path += sep + "snapshot=" + snapshot
	}
	var m backup.FilesetManifest
	if err := c.DoJSON("GET", path, nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ListFilesetSnapshots lists a file set's retained snapshots,
// oldest first; the summaries carry Snapshot and Latest. (The
// list rides on the manifest route as ?snapshots=1 — a path
// segment would collide with the chunks/{hash} route shape.)
func (c *Client) ListFilesetSnapshots(name string) ([]backup.FilesetSummary, error) {
	var out []backup.FilesetSummary
	if err := c.DoJSON("GET", "/v1/filestore/"+name+"?snapshots=1", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteFilesetSnapshot deletes one snapshot of a file set; the
// set itself (and its other snapshots) stay.
func (c *Client) DeleteFilesetSnapshot(name, snapshot string) error {
	return c.DoJSON("DELETE", "/v1/filestore/"+name+"/snapshots/"+snapshot, nil, nil)
}

// GetChunk downloads one chunk's stored bytes from the caller's
// pool (the super token reads any pool).
func (c *Client) GetChunk(hash string) ([]byte, error) {
	req, err := c.NewRequest("GET", "/v1/filestore/chunks/"+hash, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, APIError(resp)
	}
	// Stored chunks are ≤ raw MaxSize plus gzip slack.
	return io.ReadAll(io.LimitReader(resp.Body, 3<<20))
}

// DeleteFileset deletes a file set's manifest server-side; its
// chunks become garbage for the server's GC.
func (c *Client) DeleteFileset(name string) error {
	return c.DoJSON("DELETE", "/v1/filestore/"+name, nil, nil)
}
