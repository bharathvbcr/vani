package semantic

import (
	"strings"
	"testing"
)

func TestJobLexicalVeto(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b string
		want string
	}{
		{"identical", "Senior Software Engineer", "Senior Software Engineer", ""},
		{"same seniority synonym sr/senior", "Senior Software Engineer", "Sr. Software Engineer", ""},
		{"same seniority synonym intern/internship", "Software Engineer Intern", "Software Engineer Internship", ""},
		{"same track synonym front-end/frontend", "Front-End Engineer", "Frontend Engineer", ""},
		{"same track synonym ml/machine learning", "Machine Learning Engineer", "ML Engineer", ""},
		{"same season synonym fall/autumn", "Software Intern (Fall 2027)", "Software Intern (Autumn 2027)", ""},
		{"seniority mismatch senior vs staff", "Senior Software Engineer", "Staff Software Engineer", "seniority"},
		{"seniority mismatch none vs senior", "Software Engineer", "Senior Software Engineer", "seniority"},
		{"seniority mismatch level II vs III", "Software Engineer II", "Software Engineer III", "seniority"},
		{"seniority mismatch L4 vs L5", "Software Engineer (L4)", "Software Engineer (L5)", "seniority"},
		{"season mismatch summer vs winter", "Software Engineer Intern (Summer 2027)", "Software Engineer Intern (Winter 2027)", "season"},
		{"cohort year mismatch", "Software Engineer Intern (Summer 2026)", "Software Engineer Intern (Summer 2027)", "season"},
		{"track mismatch frontend vs backend", "Frontend Software Engineer", "Backend Software Engineer", "track"},
		{"track mismatch federal vs sled", "Solutions Architect (Federal)", "Solutions Architect (SLED)", "track"},
		{"track mismatch ios vs android", "Mobile Engineer (iOS)", "Mobile Engineer (Android)", "track"},
		{"multiple mismatches fixed order", "Senior Frontend Intern (Summer 2026)", "Staff Backend Intern (Winter 2027)", "seniority,season,track"},
		{"reworded same role no veto", "Software Engineer, Payments", "Payments Software Developer", ""},
		{"empty and whitespace", "", "   ", ""},
		{"oversized title clipped safely", strings.Repeat("Senior ", 100) + "Engineer", "Staff Engineer", "seniority"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := JobLexicalVeto(tc.a, tc.b); got != tc.want {
				t.Fatalf("JobLexicalVeto(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
			}
			// Symmetric.
			if got := JobLexicalVeto(tc.b, tc.a); got != tc.want {
				t.Fatalf("JobLexicalVeto(%q, %q) = %q, want %q", tc.b, tc.a, got, tc.want)
			}
		})
	}
}
