//go:build !darwin && !linux

package save

import (
	"errors"
	"os"
	"path/filepath"
)

// realPath resolves opened, the name f was opened by, and checks that it still
// is the same directory. A swap between the two steps is not caught
// (design §9.2).
func realPath(f *os.File, opened string) (string, error) {
	p, err := filepath.EvalSymlinks(opened)
	if err != nil {
		return "", err
	}
	a, err := f.Stat()
	if err != nil {
		return "", err
	}
	b, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !os.SameFile(a, b) {
		return "", errors.New("the directory was replaced")
	}
	return p, nil
}
