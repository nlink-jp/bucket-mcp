package save

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// realPath returns the path the kernel holds for an open directory.
func realPath(f *os.File, _ string) (string, error) {
	var buf [1024]byte // PATH_MAX
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return "", fmt.Errorf("F_GETPATH: %w", e)
	}
	n := bytes.IndexByte(buf[:], 0)
	if n < 0 {
		n = len(buf)
	}
	return string(buf[:n]), nil
}
