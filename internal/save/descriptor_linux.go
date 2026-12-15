package save

import (
	"os"
	"strconv"
)

// realPath returns the path the kernel holds for an open directory.
func realPath(f *os.File, _ string) (string, error) {
	return os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
}
