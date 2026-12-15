package config

import "path/filepath"

// FillReportsPaths are the Mac app's fill report logs under home, newest
// generation first: fill-reports.jsonl, then fill-reports.1.jsonl, the one the
// app rotated out. Both sit beside AppSettingsPath in the App Group container.
// A file that has not been written yet does not exist; the caller says so.
func FillReportsPaths(home string) []string {
	dir := filepath.Dir(AppSettingsPath(home))
	return []string{
		filepath.Join(dir, "fill-reports.jsonl"),
		filepath.Join(dir, "fill-reports.1.jsonl"),
	}
}

// SubmitReportsPaths are the Mac app's submit report logs under home, newest
// generation first: submit-reports.jsonl, then submit-reports.1.jsonl, the one
// the app rotated out. Both sit beside AppSettingsPath in the App Group container.
func SubmitReportsPaths(home string) []string {
	dir := filepath.Dir(AppSettingsPath(home))
	return []string{
		filepath.Join(dir, "submit-reports.jsonl"),
		filepath.Join(dir, "submit-reports.1.jsonl"),
	}
}
