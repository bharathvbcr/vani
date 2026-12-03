package faketool

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPDFToTextIsNamedAndMarkedForTheHost(t *testing.T) {
	dir := t.TempDir()
	p := PDFToText(t, dir)
	if filepath.Dir(p) != dir || filepath.Base(p) != PDFToTextName() {
		t.Fatalf("path = %q, want %s in %s", p, PDFToTextName(), dir)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("mode = %v, want a regular file", fi.Mode())
	}
	switch runtime.GOOS {
	case "windows":
		if PDFToTextName() != "pdftotext.exe" {
			t.Fatalf("name = %q on windows", PDFToTextName())
		}
	default:
		if PDFToTextName() != "pdftotext" || fi.Mode().Perm()&0o111 == 0 {
			t.Fatalf("name %q mode %v: want an executable pdftotext", PDFToTextName(), fi.Mode())
		}
	}
}
