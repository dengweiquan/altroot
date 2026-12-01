package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// altclient configuration (/etc/altroot/altclient.conf), in the
// same shell-like KEY="value" style as altroot.conf:
//
//	SERVER_URL="https://172.16.1.14:8443"
//	TOKEN="..."
//	PIN="ab:cd:..."        # optional: server certificate pin
//	SYNC_INTERVAL="300"    # seconds, >= 30, default 300
//	STATE_DIR="/var/lib/altroot/altclient"  # optional
//
// The token is the registered client's token from the console
// (never the super token: a super token has no policies).
// ALTCLIENT_CONFIG overrides the config path (tests, or a
// second instance); ALTCLIENT_STATE_DIR overrides STATE_DIR.
const defaultConfPath = "/etc/altroot/altclient.conf"

const defaultStateDir = "/var/lib/altroot/altclient"

type config struct {
	ServerURL       string
	Token           string
	PIN             string
	SyncIntervalSec int
	StateDir        string
}

func loadConfig(path string) (*config, error) {
	if path == "" {
		if v := os.Getenv("ALTCLIENT_CONFIG"); v != "" {
			path = v
		} else {
			path = defaultConfPath
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置 %s 失败: %v（altclient.conf 须含 SERVER_URL 与 TOKEN）", path, err)
	}
	kv, err := parseKV(data)
	if err != nil {
		return nil, fmt.Errorf("配置 %s 无效: %v", path, err)
	}
	cfg := &config{SyncIntervalSec: 300, StateDir: defaultStateDir}
	for k, v := range kv {
		switch k {
		case "SERVER_URL":
			cfg.ServerURL = v
		case "TOKEN":
			cfg.Token = v
		case "PIN":
			cfg.PIN = v
		case "SYNC_INTERVAL":
			n, err := strconv.Atoi(v)
			if err != nil || n < 30 {
				return nil, fmt.Errorf("SYNC_INTERVAL 须为 >= 30 的秒数，实得 %q", v)
			}
			cfg.SyncIntervalSec = n
		case "STATE_DIR":
			cfg.StateDir = v
		default:
			// Unknown keys are ignored (forward compatibility).
		}
	}
	if sd := os.Getenv("ALTCLIENT_STATE_DIR"); sd != "" {
		cfg.StateDir = sd
	}
	if cfg.ServerURL == "" {
		return nil, fmt.Errorf("配置缺少 SERVER_URL")
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("配置缺少 TOKEN")
	}
	if !filepath.IsAbs(cfg.StateDir) {
		return nil, fmt.Errorf("STATE_DIR 须为绝对路径，实得 %q", cfg.StateDir)
	}
	return cfg, nil
}

// parseKV parses shell-like KEY=value lines: '#' comments,
// blank lines skipped, one pair of surrounding quotes (single
// or double) stripped. Values are otherwise literal — no escape
// processing, so a token containing backslashes stays intact.
func parseKV(data []byte) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("第 %d 行无 = : %q", i+1, line)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') ||
			(v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k == "" {
			return nil, fmt.Errorf("第 %d 行键为空: %q", i+1, line)
		}
		out[k] = v
	}
	return out, nil
}
