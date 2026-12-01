package main

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	boolFlags := map[string]bool{"h": true, "help": true, "force": true}
	cases := []struct {
		args      []string
		wantFlags []string
		wantPos   []string
	}{
		{[]string{"testsys", "/mnt/x", "--data", "/tmp/d"}, []string{"--data", "/tmp/d"}, []string{"testsys", "/mnt/x"}},
		{[]string{"--data", "/tmp/d", "testsys", "/mnt/x"}, []string{"--data", "/tmp/d"}, []string{"testsys", "/mnt/x"}},
		{[]string{"testsys", "--data=/tmp/d", "/mnt/x"}, []string{"--data=/tmp/d"}, []string{"testsys", "/mnt/x"}},
		{[]string{"abc123", "--force"}, []string{"--force"}, []string{"abc123"}},
		{[]string{"--type", "sys", "testsys", "--volume", "lv-root", "/mnt/x"}, []string{"--type", "sys", "--volume", "lv-root"}, []string{"testsys", "/mnt/x"}},
		{[]string{}, nil, nil},
	}
	for _, c := range cases {
		flags, pos := splitArgs(c.args, boolFlags)
		if !reflect.DeepEqual(flags, c.wantFlags) || !reflect.DeepEqual(pos, c.wantPos) {
			t.Errorf("splitArgs(%q) = flags %q pos %q, want flags %q pos %q", c.args, flags, pos, c.wantFlags, c.wantPos)
		}
	}
}
