// Package exefile is the one answer to "can this path be run as a program"
// for the lookups that find a helper binary (agentcli's CLIs, the on-device
// model helper, sqlite3).
//
// Unix runs a regular file that has an execute bit. Windows keeps no execute
// bit (os.Stat reports 0666 for any writable file) and runs a program by its
// .exe name, so there a program is a regular file named .exe.
package exefile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Is reports whether p is a program this platform can run: a regular file
// (symlinks followed) with an execute bit, or on Windows one named .exe.
func Is(p string) bool {
	return is(runtime.GOOS, p)
}

func is(goos, p string) bool {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if goos == "windows" {
		return strings.EqualFold(filepath.Ext(p), ".exe")
	}
	return st.Mode().Perm()&0o111 != 0
}

// Name is the file name of the program name on this platform: name.exe on
// Windows, name elsewhere.
func Name(name string) string {
	return nameFor(runtime.GOOS, name)
}

func nameFor(goos, name string) string {
	if goos == "windows" {
		return name + ".exe"
	}
	return name
}
