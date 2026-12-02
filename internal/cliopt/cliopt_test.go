package cliopt

import (
	"reflect"
	"testing"
)

func TestScan(t *testing.T) {
	s := Spec{Command: "test", ShortHelp: true, Arity: map[rune]int{'a': 0, 'y': 0, 'h': 0, 's': 1, 'L': 2}, Repeat: map[rune]bool{'L': true}}
	got, err := s.Scan([]string{"-ays", "url", "-L", "root", "30G", "-L", "home", "50G", "--", "-path"})
	if err != nil || !got.Has('a') || !got.Has('y') || !reflect.DeepEqual(got.All('L'), []string{"root", "30G", "home", "50G"}) || !reflect.DeepEqual(got.Operands, []string{"-path"}) {
		t.Fatalf("Scan = %+v, %v", got, err)
	}
	if url, _ := got.One('s'); url != "url" {
		t.Fatalf("-s = %q", url)
	}
	if help, err := s.Scan([]string{"--help"}); err != nil || !help.Has('h') {
		t.Fatalf("--help = %+v, %v", help, err)
	}
	for _, argv := range [][]string{{"-sa", "url"}, {"-s=url"}, {"-surl"}, {"-s", "-y"}, {"-L", "root"}, {"-L", "root", "--"}, {"-aa"}, {"-Z"}, {"file", "-a"}, {"--server", "url"}, {"-h", "--help"}} {
		if _, err := s.Scan(argv); err == nil {
			t.Errorf("Scan(%q) accepted invalid arguments", argv)
		}
	}
}
