// Package fakepath makes the Unix-style absolute paths tests use as
// placeholders ("/fake/rkb", "/opt/devprism/devprism") absolute on the host.
// On Windows a path without a volume is not absolute (filepath.IsAbs), so the
// config and binary checks that rightly refuse relative paths refused these
// placeholders before the code under test ran. Nothing is expected at the path.
package fakepath

import (
	"path/filepath"
	"runtime"
	"strings"
)

// Abs returns p unchanged on Unix. On Windows a path starting with "/" gets the
// volume C: and backslashes, so "/fake/rkb" becomes C:\fake\rkb.
func Abs(p string) string {
	if runtime.GOOS == "windows" && strings.HasPrefix(p, "/") {
		return "C:" + filepath.FromSlash(p)
	}
	return p
}
