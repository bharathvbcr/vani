//go:build windows

package fileid_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/fileid"
)

// Windows opens the path for its ID, so a missing path is an error that says
// so, never the zero ID.
func TestStatOfAMissingPathIsAnError(t *testing.T) {
	id, err := fileid.Stat(filepath.Join(t.TempDir(), "missing"), nil)
	if !errors.Is(err, os.ErrNotExist) || id != (fileid.ID{}) {
		t.Fatalf("Stat(missing) = %+v, %v; want ErrNotExist", id, err)
	}
}
