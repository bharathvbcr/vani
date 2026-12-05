// Package faketool writes stand-ins for external tools that a test only needs
// the code under test to find, never to run.
package faketool

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// PDFToTextName is the file name poppler's pdftotext has on the host: Windows
// finds programs by their .exe name, Unix by the bare name and the execute bit.
func PDFToTextName() string {
	if runtime.GOOS == "windows" {
		return "pdftotext.exe"
	}
	return "pdftotext"
}

// PDFToText writes a pdftotext in dir that a PATH or tool-folder lookup
// accepts, and returns its path. The file is a stub: running it is not
// expected to work.
func PDFToText(t testing.TB, dir string) string {
	t.Helper()
	p := filepath.Join(dir, PDFToTextName())
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}
