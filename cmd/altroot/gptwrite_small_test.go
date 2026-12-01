package main

import (
	"os"
	"testing"

	"github.com/dengweiquan/altroot/internal/diskbackup"
)

// Small-image variant for sgdisk interop checks (ALTROOT_TEST_IMG).
func TestWriteGPTSmallImage(t *testing.T) {
	path := os.Getenv("ALTROOT_TEST_IMG")
	if path == "" {
		t.Skip("ALTROOT_TEST_IMG not set")
	}
	const size = 300 << 20
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	specs := []gptPartSpec{
		{TypeGUID: diskbackup.EspTypeGUID, Name: "EFI System", SizeBytes: 128 << 20},
		{TypeGUID: linuxFsGUID, Name: "boot", SizeBytes: 64 << 20},
		{TypeGUID: linuxLVMGUID, Name: "lvm", SizeBytes: 0},
	}
	if err := writeGPT(path, 512, size, specs); err != nil {
		t.Fatal(err)
	}
}
