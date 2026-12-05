//go:build !windows

package atomicfile

import (
	"os"
)

func openFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, perm)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}

func truncate(f *os.File, size int64) error {
	return f.Truncate(size)
}
