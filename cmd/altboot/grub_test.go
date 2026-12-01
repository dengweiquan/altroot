package main

import "testing"

func TestSetGrubDefaultSaved(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "numeric default replaced in place",
			in:   "GRUB_TIMEOUT=5\nGRUB_DEFAULT=0\nGRUB_CMDLINE_LINUX=\"quiet\"\n",
			want: "GRUB_TIMEOUT=5\nGRUB_DEFAULT=saved\nGRUB_CMDLINE_LINUX=\"quiet\"\n",
		},
		{
			name: "already saved is untouched",
			in:   "GRUB_DEFAULT=saved\nGRUB_TIMEOUT=5\n",
			want: "GRUB_DEFAULT=saved\nGRUB_TIMEOUT=5\n",
		},
		{
			name: "quoted value replaced",
			in:   "GRUB_DEFAULT=\"2\"\n",
			want: "GRUB_DEFAULT=saved\n",
		},
		{
			name: "no GRUB_DEFAULT line appends",
			in:   "GRUB_TIMEOUT=5\nGRUB_CMDLINE_LINUX=\"quiet\"\n",
			want: "GRUB_TIMEOUT=5\nGRUB_CMDLINE_LINUX=\"quiet\"\nGRUB_DEFAULT=saved\n",
		},
		{
			name: "only a commented line appends, comment preserved",
			in:   "#GRUB_DEFAULT=0\nGRUB_TIMEOUT=5\n",
			want: "#GRUB_DEFAULT=0\nGRUB_TIMEOUT=5\nGRUB_DEFAULT=saved\n",
		},
		{
			name: "commented and active lines: only the active one is replaced",
			in:   "#GRUB_DEFAULT=1\nGRUB_DEFAULT=0\n",
			want: "#GRUB_DEFAULT=1\nGRUB_DEFAULT=saved\n",
		},
		{
			name: "indented assignment replaced",
			in:   "  GRUB_DEFAULT=0\n",
			want: "GRUB_DEFAULT=saved\n",
		},
		{
			name: "no trailing newline, replaced",
			in:   "GRUB_DEFAULT=0",
			want: "GRUB_DEFAULT=saved",
		},
		{
			name: "no trailing newline, appended",
			in:   "GRUB_TIMEOUT=5",
			want: "GRUB_TIMEOUT=5\nGRUB_DEFAULT=saved\n",
		},
		{
			name: "empty file",
			in:   "",
			want: "GRUB_DEFAULT=saved\n",
		},
		{
			name: "similar keys are not touched",
			in:   "GRUB_DEFAULTX=0\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\n",
			want: "GRUB_DEFAULTX=0\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet\"\nGRUB_DEFAULT=saved\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := setGrubDefaultSaved(c.in); got != c.want {
				t.Fatalf("setGrubDefaultSaved(%q)\n = %q\nwant %q", c.in, got, c.want)
			}
			// The rewrite must be idempotent: a second pass
			// (e.g. ensureGrubSaved on a later run) changes
			// nothing more.
			if got := setGrubDefaultSaved(c.want); got != c.want {
				t.Fatalf("not idempotent: setGrubDefaultSaved(%q) = %q", c.want, got)
			}
		})
	}
}

func TestIsFirmwareTitle(t *testing.T) {
	cases := []struct {
		title string
		want  bool
	}{
		{"UEFI Firmware Settings", true},
		{"Debian GNU/Linux", false},
		{"UEFI Firmware Settings ", false}, // exact match only
		{"Advanced options for Debian GNU/Linux>UEFI Firmware Settings", false},
		{"", false},
	}
	for _, c := range cases {
		if got := isFirmwareTitle(c.title); got != c.want {
			t.Errorf("isFirmwareTitle(%q) = %v, want %v", c.title, got, c.want)
		}
	}
}
