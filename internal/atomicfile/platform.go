package atomicfile

import "os"

// OpenFile is os.OpenFile for a file that a writer may replace or remove while
// it is open. On Unix it is os.OpenFile. On Windows os.OpenFile does not share
// the file for deletion, so while that handle is open the file can be neither
// replaced by rename nor removed; OpenFile shares it, as Unix does implicitly.
// Every handle on a file that Rename may replace must come from OpenFile,
// OpenRead or OpenAppend.
func OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return openFile(path, flag, perm)
}

// Open is OpenFile(path, os.O_RDONLY, 0): os.Open for a file a writer may
// replace or remove while it is open.
func Open(path string) (*os.File, error) {
	return openFile(path, os.O_RDONLY, 0)
}

// ReadFile is os.ReadFile through Open, so on Windows the read never blocks a
// writer's Rename over the file (nor fails because a rename holds it).
func ReadFile(path string) ([]byte, error) {
	return readFile(path)
}

// Rename moves oldpath to newpath, replacing newpath, with the semantics of
// rename(2): a handle already open on the replaced file keeps reading the old
// contents and the path names the new file at once. os.Rename on Windows fails
// with "Access is denied" while any handle is open on newpath; Rename instead
// asks for POSIX semantics, which succeed when every open handle shares the file
// for deletion (see OpenFile).
func Rename(oldpath, newpath string) error {
	return rename(oldpath, newpath)
}

// Truncate cuts f to size. On Windows a handle opened with os.O_APPEND has no
// write-data access, which truncation needs, so Truncate reopens the same file
// for writing (proved the same file with os.SameFile) and truncates through
// that handle. On Unix it is f.Truncate.
func Truncate(f *os.File, size int64) error {
	return truncate(f, size)
}
