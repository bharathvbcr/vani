// Package fileid identifies a file apart from its name: device and inode on
// Unix, volume serial number and file index on Windows. A path whose ID
// changed names another file now, as when a new file was renamed over it.
package fileid

// ID is one file's identity. The zero ID is what a platform that exposes no
// identity gives; two zero IDs say nothing about whether the files differ.
type ID struct{ Dev, Ino uint64 }

// FromWindows packs BY_HANDLE_FILE_INFORMATION's volume serial number and
// file index. The index halves are DWORD fields, so the high half is shifted,
// not added as a second low half.
func FromWindows(volumeSerial, indexHigh, indexLow uint32) ID {
	return ID{Dev: uint64(volumeSerial), Ino: uint64(indexHigh)<<32 | uint64(indexLow)}
}
