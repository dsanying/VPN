//go:build unix

package helperrpc

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInstallMihomoRejectsNonRegularSources(t *testing.T) {
	directory := t.TempDir()
	legacy := filepath.Join(directory, "core", "sing-box")
	outside := filepath.Join(t.TempDir(), "outside")
	data := []byte("fictional executable")
	if err := os.WriteFile(outside, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])

	link := filepath.Join(t.TempDir(), "mihomo-source")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := InstallMihomo(legacy, link, digest, nil); err == nil {
		t.Fatal("symlink source accepted")
	}
	if _, err := os.Stat(MihomoPath(legacy)); !os.IsNotExist(err) {
		t.Fatal("symlink source wrote destination")
	}

	fifo := filepath.Join(t.TempDir(), "mihomo-fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	if err := InstallMihomo(legacy, fifo, digest, nil); err == nil {
		t.Fatal("fifo source accepted")
	}
	if _, err := os.Stat(MihomoPath(legacy)); !os.IsNotExist(err) {
		t.Fatal("fifo source wrote destination")
	}
}
