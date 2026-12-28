//go:build unix

package helperrpc

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// ReadRegularFile opens path without following a final symlink and rejects
// non-regular files (FIFOs, devices, sockets, directories) before reading.
// Callers run as root on app-writable paths, so O_NONBLOCK is required to
// avoid blocking forever on a FIFO.
func ReadRegularFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	return io.ReadAll(file)
}
