package main

import "testing"

func TestMountOptions(t *testing.T) {
	args, err := cliSpec.Scan([]string{"-m", "-n", "nightly", "/mnt/inspect"})
	name, _ := args.One('n')
	if err != nil || !args.Has('m') || name != "nightly" || len(args.Operands) != 1 || args.Operands[0] != "/mnt/inspect" {
		t.Fatalf("unexpected argument scan: %+v, %v", args, err)
	}
	if _, err := cliSpec.Scan([]string{"-m", "-n", "nightly", "/mnt/inspect", "-v", "lv-root"}); err == nil {
		t.Fatal("accepted options after the mount point")
	}
}
