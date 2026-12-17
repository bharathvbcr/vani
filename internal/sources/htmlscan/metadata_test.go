package htmlscan

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExtractMetadataBasicAndAnchorToggle(t *testing.T) {
	doc := `<!doctype html>
<html>
<head>
  <base href="https://careers.acme.example/root/">
  <base href="https://ignored.example/">
  <title>Careers at Acme &amp; Co</title>
  <meta property="og:site_name" content="Acme&#x0007; &amp; Co">
  <meta name="og:url" content="https://boards.greenhouse.io/acme?a=1&amp;b=2">
  <link rel="canonical" href="https://apply.workable.com/acme/j/ABC/">
  <link rel="apple-touch-icon" type="image/png" href="/icon.png">
</head>
<body>
  <iframe data-expr="x > y" src="https://boards.greenhouse.io/embed/job_board?for=acme"></iframe>
  <script src="https://jobs.ashbyhq.com/acme/embed" src="https://ignored.example/second.js"></script>
  <a href="/careers"><span>View</span><div>All Jobs</div></a>
</body>
</html>`

	t.Run("with anchors collected", func(t *testing.T) {
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if got.Truncated != "" {
			t.Fatalf("Truncated = %q, want empty", got.Truncated)
		}
		if !got.HasBase || got.BaseHref != "https://careers.acme.example/root/" {
			t.Errorf("base = (%v, %q), want first base href", got.HasBase, got.BaseHref)
		}
		if got.Title != "Careers at Acme & Co" {
			t.Errorf("Title = %q, want %q", got.Title, "Careers at Acme & Co")
		}
		if got.OGSiteName != "Acme & Co" {
			t.Errorf("OGSiteName = %q, want %q", got.OGSiteName, "Acme & Co")
		}
		if !slices.Equal(got.OGURLs, []string{"https://boards.greenhouse.io/acme?a=1&b=2"}) {
			t.Errorf("OGURLs = %v", got.OGURLs)
		}
		if len(got.Links) != 2 || got.Links[0].Rel != "canonical" || got.Links[1].Href != "/icon.png" {
			t.Errorf("Links = %+v", got.Links)
		}
		if !slices.Equal(got.Iframes, []string{"https://boards.greenhouse.io/embed/job_board?for=acme"}) {
			t.Errorf("Iframes = %v", got.Iframes)
		}
		if !slices.Equal(got.Scripts, []string{"https://jobs.ashbyhq.com/acme/embed"}) {
			t.Errorf("Scripts = %v", got.Scripts)
		}
		if len(got.Anchors) != 1 || got.Anchors[0].Href != "/careers" || got.Anchors[0].Text != "View All Jobs" {
			t.Errorf("Anchors = %+v, want [{/careers View All Jobs}]", got.Anchors)
		}
	})

	t.Run("with anchors disabled", func(t *testing.T) {
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: false})
		if len(got.Anchors) != 0 {
			t.Fatalf("Anchors = %+v, want empty when CollectAnchors=false", got.Anchors)
		}
		if len(got.Scripts) != 1 || len(got.Iframes) != 1 || len(got.Links) != 2 {
			t.Fatalf("missing non-anchor elements: scripts=%v iframes=%v links=%+v", got.Scripts, got.Iframes, got.Links)
		}
	})
}

func TestExtractMetadataHTML5EdgeCases(t *testing.T) {
	t.Run("script-escaped comment does not leak fake tags and real trailing script is extracted", func(t *testing.T) {
		doc := `<html><body>
<script><!--
  var x = "<script>var fake = '<a href=\"https://boards.greenhouse.io/decoy\">decoy</a>';</script>";
// --></script>
<script src="https://boards.greenhouse.io/embed/job_board/js?for=real"></script>
</body></html>`
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if len(got.Anchors) != 0 {
			t.Fatalf("script-escaped decoy leaked into Anchors: %+v", got.Anchors)
		}
		if !slices.Equal(got.Scripts, []string{"https://boards.greenhouse.io/embed/job_board/js?for=real"}) {
			t.Fatalf("Scripts = %v, want real script", got.Scripts)
		}
	})

	t.Run("foreign svg title does not overwrite document title", func(t *testing.T) {
		doc := `<html><head><svg><title>Icon Title</title></svg><svg><title/></svg><title>Acme Careers</title></head></html>`
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{})
		if got.Title != "Acme Careers" {
			t.Fatalf("Title = %q, want %q", got.Title, "Acme Careers")
		}
	})

	t.Run("entities are not double-unescaped", func(t *testing.T) {
		doc := `<html><head><title>A &amp;amp; B</title><meta property="og:site_name" content="A &amp;amp; B"></head></html>`
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{})
		if got.Title != "A &amp; B" {
			t.Errorf("Title = %q, want %q", got.Title, "A &amp; B")
		}
		if got.OGSiteName != "A &amp; B" {
			t.Errorf("OGSiteName = %q, want %q", got.OGSiteName, "A &amp; B")
		}
	})

	t.Run("comments including bang-close and unterminated comment do not leak tags", func(t *testing.T) {
		doc := `<html><head>
<!-- <link rel="canonical" href="https://boards.greenhouse.io/decoy1"> -->
<!-- <script src="https://boards.greenhouse.io/embed/job_board/js?for=decoy2"></script> --!>
<link rel="canonical" href="https://boards.greenhouse.io/real">
<!-- unterminated comment <iframe src="https://boards.greenhouse.io/embed/job_board?for=decoy3"></iframe>`
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{})
		if len(got.Links) != 1 || got.Links[0].Href != "https://boards.greenhouse.io/real" {
			t.Fatalf("Links = %+v, want only real canonical", got.Links)
		}
		if len(got.Scripts) != 0 || len(got.Iframes) != 0 {
			t.Fatalf("commented tags leaked: scripts=%v iframes=%v", got.Scripts, got.Iframes)
		}
	})

	t.Run("byte and token caps stop scanning cleanly", func(t *testing.T) {
		doc := `<script src="https://boards.greenhouse.io/embed/job_board/js?for=first"></script>` +
			strings.Repeat("<div></div>", 500) +
			`<script src="https://boards.greenhouse.io/embed/job_board/js?for=late"></script>`

		byBytes := ExtractMetadata(strings.NewReader(doc), MetadataOptions{MaxBytes: 128})
		if !strings.Contains(byBytes.Truncated, "byte limit") {
			t.Errorf("MaxBytes Truncated = %q, want byte limit note", byBytes.Truncated)
		}
		if !slices.Equal(byBytes.Scripts, []string{"https://boards.greenhouse.io/embed/job_board/js?for=first"}) {
			t.Errorf("MaxBytes Scripts = %v, want only first", byBytes.Scripts)
		}

		byTokens := ExtractMetadata(strings.NewReader(doc), MetadataOptions{MaxTokens: 50})
		if !strings.Contains(byTokens.Truncated, "token limit") {
			t.Errorf("MaxTokens Truncated = %q, want token limit note", byTokens.Truncated)
		}
		if !slices.Equal(byTokens.Scripts, []string{"https://boards.greenhouse.io/embed/job_board/js?for=first"}) {
			t.Errorf("MaxTokens Scripts = %v, want only first", byTokens.Scripts)
		}
	})
}

func TestExtractMetadataStressLinear1MiB(t *testing.T) {
	t.Run("1 MiB comment-heavy input", func(t *testing.T) {
		unit := "<!-- comment body --!>"
		doc := strings.Repeat(unit, (1<<20)/len(unit)) +
			`<script src="https://boards.greenhouse.io/embed/job_board/js?for=acme"></script>`
		start := time.Now()
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("comment-heavy 1 MiB scan took %v, want linear runtime", took)
		}
		if got.Truncated != "" {
			t.Fatalf("unexpected truncation: %q", got.Truncated)
		}
		if !slices.Equal(got.Scripts, []string{"https://boards.greenhouse.io/embed/job_board/js?for=acme"}) {
			t.Fatalf("Scripts = %v, want trailing script", got.Scripts)
		}
	})

	t.Run("1 MiB deeply nested input", func(t *testing.T) {
		const depth = 50_000 // 50k * len("<div></div>") = 550 KiB, ~100k tokens < DefaultMaxTokens
		doc := strings.Repeat("<div>", depth) +
			`<script src="https://jobs.ashbyhq.com/acme/embed"></script>` +
			strings.Repeat("</div>", depth)
		start := time.Now()
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("deeply nested scan took %v, want linear runtime", took)
		}
		if got.Truncated != "" {
			t.Fatalf("unexpected truncation: %q", got.Truncated)
		}
		if !slices.Equal(got.Scripts, []string{"https://jobs.ashbyhq.com/acme/embed"}) {
			t.Fatalf("Scripts = %v, want nested script", got.Scripts)
		}
	})
}

func BenchmarkExtractMetadataCommentHeavy1MiB(b *testing.B) {
	unit := "<!-- comment body -->"
	doc := strings.Repeat(unit, (1<<20)/len(unit)) +
		`<script src="https://boards.greenhouse.io/embed/job_board/js?for=acme"></script>`
	b.ReportAllocs()
	b.SetBytes(int64(len(doc)))
	b.ResetTimer()
	for range b.N {
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if len(got.Scripts) != 1 {
			b.Fatalf("Scripts = %v, want 1", got.Scripts)
		}
	}
}

func BenchmarkExtractMetadataDeeplyNested1MiB(b *testing.B) {
	const depth = 50_000
	doc := strings.Repeat("<div>", depth) +
		`<script src="https://jobs.ashbyhq.com/acme/embed"></script>` +
		strings.Repeat("</div>", depth)
	b.ReportAllocs()
	b.SetBytes(int64(len(doc)))
	b.ResetTimer()
	for range b.N {
		got := ExtractMetadata(strings.NewReader(doc), MetadataOptions{CollectAnchors: true})
		if len(got.Scripts) != 1 {
			b.Fatalf("Scripts = %v, want 1", got.Scripts)
		}
	}
}
