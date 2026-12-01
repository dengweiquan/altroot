package run

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

)

func TestDetectEnglish(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"LANG": "zh_CN.UTF-8"}, false},
		{map[string]string{"LANG": "en_US.UTF-8"}, true},
		{map[string]string{"LANG": "C"}, true},
		{map[string]string{"LC_ALL": "zh_TW.UTF-8", "LANG": "en_US.UTF-8"}, false},
		{map[string]string{"LC_ALL": "en_GB.UTF-8", "LANG": "zh_CN.UTF-8"}, true},
		{map[string]string{"ALTROOT_LANG": "en", "LANG": "zh_CN.UTF-8"}, true},
		{map[string]string{"ALTROOT_LANG": "zh", "LANG": "en_US.UTF-8"}, false},
		{map[string]string{}, true},
	}
	keys := []string{"ALTROOT_LANG", "LC_ALL", "LC_MESSAGES", "LANG"}
	for _, c := range cases {
		for _, k := range keys {
			t.Setenv(k, c.env[k]) // "" unsets for our purposes (skipped)
		}
		if got := detectEnglish(); got != c.want {
			t.Fatalf("env %v: detectEnglish = %v, want %v", c.env, got, c.want)
		}
	}
}

var verbRe = regexp.MustCompile(`%[#0\- +]*\d*(?:\.\d+)?[vdsqtfbcxXUeEgGoO%]`)

func verbs(s string) []string {
	var out []string
	for _, m := range verbRe.FindAllString(s, -1) {
		if m == "%%" {
			continue
		}
		out = append(out, m[len(m)-1:])
	}
	return out
}

// Every catalog translation must carry the same format verbs as
// its Chinese original, in the same order — a mismatch would
// garble (or panic) the message at runtime.
func TestCatalogVerbParity(t *testing.T) {
	for zh, en := range catalog {
		zv, ev := verbs(zh), verbs(en)
		if len(zv) != len(ev) {
			t.Errorf("verb count mismatch:\n zh %q %v\n en %q %v", zh, zv, en, ev)
			continue
		}
		for i := range zv {
			if zv[i] != ev[i] {
				t.Errorf("verb %d mismatch:\n zh %q %v\n en %q %v", i, zh, zv, en, ev)
				break
			}
		}
	}
}

// captureVersion runs PrintVersion with stdout captured.
func captureVersion(t *testing.T, prog string) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	PrintVersion(prog, "9.9.9-test")
	w.Close()
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// Open-source client: -V always reports the open edition.
// There is no evaluation period and no license file, so the
// eval/licensed sub-cases do not exist; even an expired eval
// stamp and a missing license file must not change the output.
func TestPrintVersionOpen(t *testing.T) {
	oldEnglish := English
	English = false
	defer func() { English = oldEnglish }()

	dir := t.TempDir()
	t.Setenv("ALTROOT_LICENSE", filepath.Join(dir, "no-license"))
	t.Setenv("ALTROOT_EVAL_START", filepath.Join(dir, "eval-start"))
	out := captureVersion(t, "altroot")
	if !strings.Contains(out, "版本类型：开源版（Apache-2.0）") {
		t.Errorf("-V missing open edition line:\n%s", out)
	}
	for _, want := range []string{"评估版", "授权版", "许可证"} {
		if strings.Contains(out, want) {
			t.Errorf("-V mentions %q in the open client:\n%s", want, out)
		}
	}
}
