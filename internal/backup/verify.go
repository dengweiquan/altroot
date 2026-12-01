package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// HashFile returns the hex SHA-256 and the byte size of the file at
// path. Shared by altserver (commit verification) and the
// client's local-directory mode, which applies exactly the server's
// commit checks to files on disk.
func HashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// VerifyPayloads checks that every payload file listed in the
// manifest exists in payloadDir and matches its recorded size and
// SHA-256. This is the payload half of a commit: altserver runs
// it on the staging area before promoting a backup, and a local
// backup runs the identical check before its staging directory is
// renamed into place, so a backup set means the same thing in both
// stores.
func VerifyPayloads(payloadDir string, m *Manifest) error {
	for _, f := range m.Files {
		sum, size, err := HashFile(filepath.Join(payloadDir, f.Name))
		if err != nil {
			return fmt.Errorf("payload %s 缺失: %w", f.Name, err)
		}
		if size != f.SizeBytes || sum != f.SHA256 {
			return fmt.Errorf(
				"payload %s 校验不符（清单 size=%d sha256=%s，实际 size=%d sha256=%s）",
				f.Name, f.SizeBytes, f.SHA256, size, sum)
		}
	}
	return nil
}
