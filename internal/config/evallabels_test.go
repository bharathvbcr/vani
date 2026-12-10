package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalLabelsDirsValidation(t *testing.T) {
	base := Default()
	abs1 := filepath.Join(t.TempDir(), "labels1")
	abs2 := filepath.Join(t.TempDir(), "labels2")

	t.Run("valid dirs and opt-in flag", func(t *testing.T) {
		c := base
		c.EvalLabelsDirs = []string{abs1, abs2}
		c.RewriteExternalEvalLabels = true
		if err := c.Validate(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("relative path refused", func(t *testing.T) {
		c := base
		c.EvalLabelsDirs = []string{"eval/jd_triage"}
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "eval_labels_dirs") || !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("err = %v, want absolute path error", err)
		}
	})

	t.Run("duplicate dir refused", func(t *testing.T) {
		c := base
		c.EvalLabelsDirs = []string{abs1, abs1 + string(filepath.Separator)}
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "twice") {
			t.Fatalf("err = %v, want duplicate error", err)
		}
	})

	t.Run("over cap refused", func(t *testing.T) {
		c := base
		root := t.TempDir()
		dirs := make([]string, MaxEvalLabelsDirs+1)
		for i := range dirs {
			dirs[i] = filepath.Join(root, fmt.Sprintf("d%d", i))
		}
		c.EvalLabelsDirs = dirs
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "at most") {
			t.Fatalf("err = %v, want cap error", err)
		}
	})
}
