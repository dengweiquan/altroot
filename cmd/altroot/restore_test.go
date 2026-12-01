package main

import "testing"

func TestParseFstabUUIDs(t *testing.T) {
	content := `# comment line
UUID=AAAA-1111 / ext4 defaults 0 1
UUID=BBBB-2222 /boot ext4 defaults 0 2
UUID=CCCC-3333 /boot/efi vfat umask=0077 0 1
UUID=DDDD-4444 none swap sw 0 0
/dev/mapper/vg-home /home ext4 defaults 0 2
UUID=EEEE-5555 /var xfs defaults 0 2
`
	got := parseFstabUUIDs(content)
	want := map[string]string{
		"/":         "AAAA-1111",
		"/boot":     "BBBB-2222",
		"/boot/efi": "CCCC-3333",
		"swap":      "DDDD-4444",
		"/var":      "EEEE-5555",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("mount %s: got %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got["/home"]; ok {
		t.Error("device-path entry must not be collected")
	}
}
