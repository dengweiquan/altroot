package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseKV(t *testing.T) {
	kv, err := parseKV([]byte("# comment\n\nSERVER_URL=\"https://h:8443\"\nTOKEN='abc'\nPIN=ab:cd\nEMPTY=\n"))
	if err != nil {
		t.Fatal(err)
	}
	if kv["SERVER_URL"] != "https://h:8443" || kv["TOKEN"] != "abc" || kv["PIN"] != "ab:cd" || kv["EMPTY"] != "" {
		t.Fatalf("parseKV: %+v", kv)
	}
	if _, err := parseKV([]byte("NOEQUALS\n")); err == nil {
		t.Errorf("line without = should fail")
	}
	if _, err := parseKV([]byte("=v\n")); err == nil {
		t.Errorf("empty key should fail")
	}
}

func writeConf(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "altclient.conf")
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	p := writeConf(t, "SERVER_URL=https://h:8443\nTOKEN=tok\n")
	cfg, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerURL != "https://h:8443" || cfg.Token != "tok" || cfg.SyncIntervalSec != 300 || cfg.StateDir != defaultStateDir {
		t.Fatalf("defaults wrong: %+v", cfg)
	}

	p = writeConf(t, "SERVER_URL=https://h:8443\nTOKEN=tok\nSYNC_INTERVAL=60\nSTATE_DIR=/tmp/altclient-test\n")
	cfg, err = loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SyncIntervalSec != 60 || cfg.StateDir != "/tmp/altclient-test" {
		t.Fatalf("overrides wrong: %+v", cfg)
	}

	for _, body := range []string{
		"TOKEN=tok\n",                 // missing SERVER_URL
		"SERVER_URL=https://h:8443\n", // missing TOKEN
		"SERVER_URL=https://h:8443\nTOKEN=t\nSYNC_INTERVAL=10\n", // too frequent
		"SERVER_URL=https://h:8443\nTOKEN=t\nSYNC_INTERVAL=abc\n",
		"SERVER_URL=https://h:8443\nTOKEN=t\nSTATE_DIR=relative/path\n",
	} {
		if _, err := loadConfig(writeConf(t, body)); err == nil {
			t.Errorf("config %q should fail", body)
		}
	}
	// Unknown keys are ignored (forward compatibility).
	p = writeConf(t, "SERVER_URL=https://h:8443\nTOKEN=tok\nFUTURE_OPT=1\n")
	if _, err := loadConfig(p); err != nil {
		t.Errorf("unknown key should be ignored: %v", err)
	}
	// ALTCLIENT_STATE_DIR overrides STATE_DIR.
	t.Setenv("ALTCLIENT_STATE_DIR", "/tmp/altclient-env")
	cfg, err = loadConfig(writeConf(t, "SERVER_URL=https://h:8443\nTOKEN=tok\nSTATE_DIR=/tmp/altclient-conf\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDir != "/tmp/altclient-env" {
		t.Fatalf("env STATE_DIR override: %q", cfg.StateDir)
	}
}
