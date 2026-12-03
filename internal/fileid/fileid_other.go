//go:build !windows

package fileid

import (
	"io/fs"
	"os"
	"syscall"
)

// Of is the identity of the open file f.
func Of(f *os.File) (ID, error) {
	fi, err := f.Stat()
	if err != nil {
		return ID{}, err
	}
	return fromInfo(fi), nil
}

// Stat is the identity of the file at path, which fi is a stat of. Here it is
// read from fi: the file is not opened, so a FIFO with no writer cannot block
// it.
func Stat(_ string, fi fs.FileInfo) (ID, error) {
	return fromInfo(fi), nil
}

// fromInfo is fi's device and inode, or the zero ID when the platform's stat
// does not carry them.
func fromInfo(fi fs.FileInfo) ID {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return ID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)} //nolint:unconvert // Dev is int32 on darwin, uint64 on linux
	}
	return ID{}
}
