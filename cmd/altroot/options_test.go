package main

import (
	"strings"
	"testing"
)

func TestParseCLI(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		op   rune
	}{
		{[]string{"-cuy", "-g", "vg-alt", "/dev/sdb"}, 'c'},
		{[]string{"-c", "-L", "root", "30G", "-L", "home", "50G", "--", "/dev/sdb"}, 'c'},
		{[]string{"-Cwy"}, 'C'}, {[]string{"-U"}, 'U'},
		{[]string{"-m", "--", "-path"}, 'm'}, {[]string{"-bf", "-d", "/tmp"}, 'b'},
		{[]string{"-l", "-s", "https://backup", "-n", "docs"}, 'l'},
		{[]string{"-R", "-d", "/tmp", "-n", "docs", "/dev/sdb"}, 'R'},
		{[]string{"--help"}, 'h'},
	} {
		o, err := Parse(tc.argv)
		if err != nil || o.Op != tc.op {
			t.Errorf("Parse(%q) = %+v, %v", tc.argv, o, err)
		}
	}
	for _, argv := range [][]string{
		{"-c"}, {"-c", "/dev/sdb", "-y"}, {"-cu", "-B", "auto", "/dev/sdb"}, {"-c", "-L", "root", "invalid", "/dev/sdb"},
		{"-qC"}, {"-hV"}, {"-m", "a", "b"}, {"-R", "-d", "/tmp", "-n", "docs"},
		{"-r", "-d", "/tmp", "-n", "docs", "-S", "20261023T041500Z"}, {"-b", "-s", "url", "-d", "/tmp"},
	} {
		if _, err := Parse(argv); err == nil {
			t.Errorf("Parse(%q) accepted invalid arguments", argv)
		}
	}
	_, err := Parse([]string{"clone", "--target=/dev/sdb", "--sync"})
	if err == nil || !strings.Contains(err.Error(), "altroot -cu") {
		t.Fatalf("migration error = %v", err)
	}
}
