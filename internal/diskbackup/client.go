package diskbackup

import (
	"bytes"
	"encoding/json"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/netcli"
)

func (c *Client) List() ([]BackupSummary, error) {
	req, err := c.NC.NewRequest("GET", "/v1/backups", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.NC.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, netcli.APIError(resp)
	}
	var out []BackupSummary
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) PutManifest(m *backup.Manifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	req, err := c.NC.NewRequest("PUT", "/v1/backups/"+m.Name+"/manifest", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	resp, err := c.NC.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return netcli.APIError(resp)
	}
	return nil
}

// putCatalog uploads one payload's pack-time directory catalog.
// It is best-effort by contract: any failure — including an
// older server that does not know the endpoint — only costs
// the catalog. The caller logs a warning and continues the
// backup without it; browsing then falls back to a scan.
func (c *Client) PutCatalog(name, file string, body []byte) error {
	if len(body) == 0 {
		return nil
	}
	req, err := c.NC.NewRequest("PUT", "/v1/backups/"+name+"/catalog/"+file, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := c.NC.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return netcli.APIError(resp)
	}
	return nil
}

func (c *Client) Commit(name string, force bool) error {
	raw, _ := json.Marshal(map[string]bool{"force": force})
	req, err := c.NC.NewRequest("POST", "/v1/backups/"+name+"/commit", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	resp, err := c.NC.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return netcli.APIError(resp)
	}
	return nil
}

// Client is the server side of a whole-disk backup: a netcli
// connection (already dialed by the caller, so the caller's machine
// code, token, and TLS pin behavior are preserved) plus the spool
// directory choice. cmd/altroot builds it from its srvClient;
// cmd/altclient builds it from its dial() result, which already
// carries the client machine code.
type Client struct {
	NC *netcli.Client
	// SpoolDir is the --spool-dir value ("" = ALTROOT_SPOOL_DIR or
	// the payload cache dir; see ResolveSpoolDir). It applies to
	// backup spool only, never to the download cache.
	SpoolDir string
}

// ResolveSpoolDir resolves this client's spool directory.
func (c *Client) ResolveSpoolDir() (string, error) {
	return ResolveSpoolDir(c.SpoolDir)
}

// BackupSummary is one backup set as listed by the server.
type BackupSummary struct {
	Name           string `json:"name"`
	Hostname       string `json:"hostname"`
	CreatedAt      string `json:"created_at"`
	AltrootVersion string `json:"altroot_version"`
	Files          int    `json:"files"`
	TotalSize      int64  `json:"total_size"`
}
