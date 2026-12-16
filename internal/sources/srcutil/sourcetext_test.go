package srcutil

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestSourceText(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"no synthesized lines", "Build.\n\nShip.", "Build.\n\nShip."},
		{"pay line", "Pay range: USD 1 – 2 per year\n\nBuild.", "Build."},
		{"compensation line", "Compensation: $1 - $2\n\nBuild.", "Build."},
		{"several lines and blanks", "Pay range: USD 1 – 2\nPay range: CAD 3 – 4\n\n\nCompensation: x\n\nBuild.\nShip.", "Build.\nShip."},
		{"only synthesized", "Pay range: USD 1 – 2 per year", ""},
		{"indented synthesized", "  Pay range: USD 1 – 2\n\nBuild.", "Build."},
		{"pay-shaped after board text stays", "Build.\n\nPay range: USD 1 – 2", "Build.\n\nPay range: USD 1 – 2"},
		{"prefix inside a line stays", "Our Pay range: USD 1 – 2\n\nBuild.", "Our Pay range: USD 1 – 2\n\nBuild."},
		{"prefix without its space stays", "Pay range:USD 1\n\nBuild.", "Pay range:USD 1\n\nBuild."},
		{"case matters", "pay range: USD 1 – 2\n\nBuild.", "pay range: USD 1 – 2\n\nBuild."},
	}
	for _, c := range cases {
		if got := SourceText(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// A long run of synthesized lines is consumed in one pass, never more.
func TestSourceTextOversized(t *testing.T) {
	var b []byte
	for len(b) < MaxDescription {
		b = append(b, "Pay range: USD 1 – 2\n"...)
	}
	b = append(b, "Build."...)
	if got := SourceText(string(b)); got != "Build." {
		t.Fatalf("got %q", got)
	}
}

func TestCompensationLine(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{" \n\t", ""},
		{"$1 - $2", "Compensation: $1 - $2"},
		{" $1 -\n $2 ", "Compensation: $1 - $2"},
	}
	for _, c := range cases {
		if got := CompensationLine(c.in); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSourceTextFor(t *testing.T) {
	cases := []struct {
		name string
		ats  posting.ATS
		in   string
		want string
	}{
		{
			name: "dice strips trailing single-line skills",
			ats:  posting.Dice,
			in:   "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
			want: "Build distributed systems.",
		},
		{
			name: "dice strips lead lines and trailing single-line skills",
			ats:  posting.Dice,
			in:   "Pay range: USD 150000 – 180000 per year\nRole: full-time\n\nBuild distributed systems.\n\nSkills\nGo, Rust",
			want: "Build distributed systems.",
		},
		{
			name: "dice strips only trailing skills when earlier skills section exists",
			ats:  posting.Dice,
			in:   "Intro.\n\nSkills\nPrior employer skills\n\nResponsibilities.\n\nSkills\nGo, Rust",
			want: "Intro.\n\nSkills\nPrior employer skills\n\nResponsibilities.",
		},
		{
			name: "dice fails closed on multi-line trailing skills block",
			ats:  posting.Dice,
			in:   "Build systems.\n\nSkills\n- Go\n- Rust",
			want: "Build systems.\n\nSkills\n- Go\n- Rust",
		},
		{
			name: "dice fails closed on mid-body skills followed by another section",
			ats:  posting.Dice,
			in:   "Build systems.\n\nSkills\nGo, Rust\n\nBenefits\n401k",
			want: "Build systems.\n\nSkills\nGo, Rust\n\nBenefits\n401k",
		},
		{
			name: "dice fails closed on empty trailing skills line",
			ats:  posting.Dice,
			in:   "Build systems.\n\nSkills\n   ",
			want: "Build systems.\n\nSkills\n   ",
		},
		{
			name: "dice fails closed when skills has no preceding body",
			ats:  posting.Dice,
			in:   "Skills\nGo, Rust",
			want: "Skills\nGo, Rust",
		},
		{
			name: "greenhouse keeps trailing single-line skills intact",
			ats:  posting.Greenhouse,
			in:   "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
			want: "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
		},
		{
			name: "lever keeps trailing single-line skills intact",
			ats:  posting.Lever,
			in:   "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
			want: "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
		},
		{
			name: "empty ats keeps trailing single-line skills intact",
			ats:  "",
			in:   "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
			want: "Build distributed systems.\n\nSkills\nGo, Kubernetes, SQL",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SourceTextFor(c.ats, c.in); got != c.want {
				t.Errorf("SourceTextFor(%q, %q) = %q, want %q", c.ats, c.in, got, c.want)
			}
		})
	}
}
