package scorecard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnvJSONOut and EnvMarkdownOut are optional environment variables enabling
// scorecard export from offline Go evaluation gate tests.
const (
	EnvJSONOut     = "VANI_EVAL_JSON_OUT"
	EnvMarkdownOut = "VANI_EVAL_MD_OUT"
)

// ExportResult reports which files were written by Export / ExportFromEnv.
type ExportResult struct {
	JSONPath     string
	MarkdownPath string
}

// Export writes sc to jsonOut and/or mdOut when non-empty.
//
// Each target may be either an explicit file path (ending in .json / .md) or a
// directory path, in which case the file is written as <dir>/<suite-slug>.<ext>.
// Parent directories are created automatically.
func Export(sc Scorecard, jsonOut, mdOut string) (ExportResult, error) {
	var res ExportResult
	if jsonOut == "" && mdOut == "" {
		return res, nil
	}
	if sc.SchemaVersion == 0 {
		sc.Finalize()
	}
	slug := suiteSlug(sc.SuiteName)

	if jsonOut != "" {
		path := resolveExportPath(jsonOut, slug, ".json")
		raw, err := sc.JSON()
		if err != nil {
			return res, fmt.Errorf("marshal scorecard %q: %w", sc.SuiteName, err)
		}
		if err := writeFileWithDir(path, raw); err != nil {
			return res, fmt.Errorf("write scorecard JSON %s: %w", path, err)
		}
		res.JSONPath = path
	}

	if mdOut != "" {
		path := resolveExportPath(mdOut, slug, ".md")
		md := sc.Markdown()
		if err := writeFileWithDir(path, []byte(md)); err != nil {
			return res, fmt.Errorf("write scorecard Markdown %s: %w", path, err)
		}
		res.MarkdownPath = path
	}

	return res, nil
}

// ExportFromEnv reads VANI_EVAL_JSON_OUT and VANI_EVAL_MD_OUT and exports sc
// when either is set. When both are empty it is a no-op.
func ExportFromEnv(sc Scorecard) (ExportResult, error) {
	return Export(sc, strings.TrimSpace(os.Getenv(EnvJSONOut)), strings.TrimSpace(os.Getenv(EnvMarkdownOut)))
}

func resolveExportPath(target, slug, ext string) string {
	cleaned := filepath.Clean(target)
	if info, err := os.Stat(cleaned); err == nil && info.IsDir() {
		return filepath.Join(cleaned, slug+ext)
	}
	if strings.HasSuffix(target, string(filepath.Separator)) || strings.HasSuffix(target, "/") {
		return filepath.Join(cleaned, slug+ext)
	}
	if strings.EqualFold(filepath.Ext(cleaned), ext) {
		return cleaned
	}
	return filepath.Join(cleaned, slug+ext)
}

func suiteSlug(name string) string {
	if name == "" {
		return "scorecard"
	}
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "scorecard"
	}
	return out
}

func writeFileWithDir(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
