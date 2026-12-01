package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSetfiles installs an executable named "setfiles" that
// records its arguments to recordFile and exits with code.
// It returns the record path; PATH is restored by t.Setenv.
func fakeSetfiles(t *testing.T, code int) string {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + record + "\n"
	if code != 0 {
		script += "exit " + string(rune('0'+code)) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "setfiles"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return record
}

func policyTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	ctx := filepath.Join(root, "etc/selinux/targeted/contexts/files")
	if err := os.MkdirAll(ctx, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctx, "file_contexts"), []byte("/etc/passwd gen_context(system_u:object_r:passwd_file_t,s0)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRelabelTreeInvokesSetfiles(t *testing.T) {
	record := fakeSetfiles(t, 0)
	root := policyTree(t)
	if !relabelTree(root) {
		t.Fatal("relabelTree should report true when setfiles runs clean")
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(raw))
	// setfiles -r <root> <file_contexts> <root>
	if len(args) != 4 || args[0] != "-r" || args[1] != root || args[3] != root {
		t.Fatalf("unexpected setfiles args %q", args)
	}
	if !strings.HasSuffix(args[2], "etc/selinux/targeted/contexts/files/file_contexts") {
		t.Fatalf("unexpected file_contexts arg %q", args[2])
	}
}

func TestRelabelTreeSkipsWithoutPolicy(t *testing.T) {
	record := fakeSetfiles(t, 0)
	root := t.TempDir() // no etc/selinux policy inside
	if relabelTree(root) {
		t.Fatal("relabelTree should report false without file_contexts")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("setfiles must not run when the tree has no policy")
	}
}

func TestRelabelTreeSkipsWithoutSetfiles(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no setfiles anywhere on PATH
	if relabelTree(policyTree(t)) {
		t.Fatal("relabelTree should report false without setfiles")
	}
}

func TestRelabelTreeReportsFailure(t *testing.T) {
	fakeSetfiles(t, 1)
	if relabelTree(policyTree(t)) {
		t.Fatal("relabelTree should report false when setfiles fails")
	}
}
