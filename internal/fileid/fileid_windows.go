//go:build windows

package fileid

import (
	"io/fs"
	"os"
	"syscall"
)

// os.FileInfo.Sys on Windows is *syscall.Win32FileAttributeData, which has no
// file index, so the identity is read from a handle.

// Of is the identity of the open file f.
func Of(f *os.File) (ID, error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info); err != nil {
		return ID{}, &os.PathError{Op: "GetFileInformationByHandle", Path: f.Name(), Err: err}
	}
	return FromWindows(info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

// Stat is the identity of the file at path; fi is unused here. The path is
// opened for no access with every sharing mode, as os.SameFile does, so the
// open neither fails on nor blocks another handle, and a rename or delete of
// the file goes ahead while it is open. It follows symlinks, as os.Stat does.
// A failed open or query is returned: an unreadable path is not a new file.
func Stat(path string, _ fs.FileInfo) (id ID, err error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ID{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(p, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return ID{}, &os.PathError{Op: "CreateFile", Path: path, Err: err}
	}
	defer func() {
		if cerr := syscall.CloseHandle(h); cerr != nil && err == nil {
			id, err = ID{}, &os.PathError{Op: "CloseHandle", Path: path, Err: cerr}
		}
	}()
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		return ID{}, &os.PathError{Op: "GetFileInformationByHandle", Path: path, Err: err}
	}
	return FromWindows(info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}
