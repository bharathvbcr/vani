package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func makeTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, body := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:])
}

func makeManifestJSON(t *testing.T, downloadURL, digest string) []byte {
	t.Helper()
	type fileEntry struct {
		Platform    string `json:"platform"`
		Arch        string `json:"arch"`
		DownloadURL string `json:"download_url"`
		SHA256      string `json:"sha256"`
	}
	type versionEntry struct {
		Version string      `json:"version"`
		Stable  bool        `json:"stable"`
		Files   []fileEntry `json:"files"`
	}
	b, err := json.Marshal([]versionEntry{{
		Version: "1.27.4",
		Stable:  true,
		Files: []fileEntry{{
			Platform:    runtime.GOOS,
			Arch:        runtime.GOARCH,
			DownloadURL: downloadURL,
			SHA256:      digest,
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func httpResp(status int, body []byte, headers map[string]string) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestValidateGoDownloadURL(t *testing.T) {
	good := []string{
		"https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
		"https://GitHub.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
		"https://github.com:443/actions/go-versions/releases/download/1.27.4/go.tar.gz",
		"https://objects.githubusercontent.com/github-production-release-asset-123/go.tar.gz",
		"https://release-assets.githubusercontent.com/github-production-release-asset-123/go.tar.gz",
	}
	for _, u := range good {
		if err := validateGoDownloadURL(u); err != nil {
			t.Errorf("validateGoDownloadURL(%q) unexpected error: %v", u, err)
		}
	}

	bad := []string{
		"",
		"http://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
		"http://127.0.0.1:8080/go.tar.gz",
		"https://evil.example.com/go.tar.gz",
		"https://github.com.evil.example.com/go.tar.gz",
		"https://notgithub.com/go.tar.gz",
		"https://127.0.0.1/go.tar.gz",
		"https://github.com:8443/go.tar.gz",
		"https://user:pass@github.com/go.tar.gz",
		"file:///etc/passwd",
		"ftp://github.com/go.tar.gz",
		"/relative/go.tar.gz",
	}
	for _, u := range bad {
		if err := validateGoDownloadURL(u); err == nil {
			t.Errorf("validateGoDownloadURL(%q) expected error, got nil", u)
		}
	}
}

func TestValidateSHA256(t *testing.T) {
	lower := strings.Repeat("a1", 32)
	upper := strings.ToUpper(lower)
	got, err := validateSHA256(lower)
	if err != nil || got != lower {
		t.Fatalf("validateSHA256(%q) = %q, %v; want %q, nil", lower, got, err, lower)
	}
	got, err = validateSHA256(upper)
	if err != nil || got != lower {
		t.Fatalf("validateSHA256(%q) = %q, %v; want %q, nil", upper, got, err, lower)
	}

	bad := []string{
		"",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("z", 64),
		" " + lower,
		lower + "\n",
	}
	for _, d := range bad {
		if _, err := validateSHA256(d); err == nil {
			t.Errorf("validateSHA256(%q) expected error, got nil", d)
		}
	}
}

func TestInstallGoRejectionsAndTempIsolation(t *testing.T) {
	tgzBytes, goodSHA := makeTarGz(t, map[string]string{
		"canary.txt": "should-not-extract",
	})
	wrongSHA := strings.Repeat("0", 64)
	if wrongSHA == goodSHA {
		wrongSHA = strings.Repeat("f", 64)
	}

	cases := []struct {
		name        string
		downloadURL string
		sha256      string
		maxBytes    int64
		roundTrip   func(*http.Request) (*http.Response, error)
		wantErr     string
	}{
		{
			name:        "missing sha256",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      "",
			maxBytes:    maxGoArchive,
			wantErr:     "invalid sha256",
		},
		{
			name:        "malformed sha256",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      "not-a-sha256",
			maxBytes:    maxGoArchive,
			wantErr:     "invalid sha256",
		},
		{
			name:        "plain http download url",
			downloadURL: "http://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      goodSHA,
			maxBytes:    maxGoArchive,
			wantErr:     "must use https",
		},
		{
			name:        "disallowed host",
			downloadURL: "https://evil.example.com/go.tar.gz",
			sha256:      goodSHA,
			maxBytes:    maxGoArchive,
			wantErr:     "not allowlisted",
		},
		{
			name:        "redirect to disallowed host",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      goodSHA,
			maxBytes:    maxGoArchive,
			roundTrip: func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "github.com" {
					return httpResp(http.StatusFound, nil, map[string]string{
						"Location": "https://evil.example.com/go.tar.gz",
					}), nil
				}
				return httpResp(http.StatusOK, tgzBytes, nil), nil
			},
			wantErr: "not allowlisted",
		},
		{
			name:        "redirect to plain http on allowlisted host",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      goodSHA,
			maxBytes:    maxGoArchive,
			roundTrip: func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "github.com" {
					return httpResp(http.StatusFound, nil, map[string]string{
						"Location": "http://objects.githubusercontent.com/go.tar.gz",
					}), nil
				}
				return httpResp(http.StatusOK, tgzBytes, nil), nil
			},
			wantErr: "must use https",
		},
		{
			name:        "mismatched sha256",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      wrongSHA,
			maxBytes:    maxGoArchive,
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return httpResp(http.StatusOK, tgzBytes, nil), nil
			},
			wantErr: "sha256 mismatch",
		},
		{
			name:        "oversized archive by streaming limit",
			downloadURL: "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz",
			sha256:      goodSHA,
			maxBytes:    int64(len(tgzBytes) - 1),
			roundTrip: func(r *http.Request) (*http.Response, error) {
				resp := httpResp(http.StatusOK, tgzBytes, nil)
				resp.ContentLength = -1 // simulate chunked response without Content-Length
				return resp, nil
			},
			wantErr: "larger than",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			t.Setenv("TMPDIR", tmpDir)

			// Pre-create predictable $TMPDIR/go.tgz symlink to ensure installGo never touches it.
			target := filepath.Join(t.TempDir(), "symlink_target.txt")
			const sentinel = "untouched-symlink-target\n"
			if err := os.WriteFile(target, []byte(sentinel), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(tmpDir, "go.tgz")); err != nil {
				t.Fatal(err)
			}

			manifestBytes := makeManifestJSON(t, tc.downloadURL, tc.sha256)
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.String() == goManifestURL {
						return httpResp(http.StatusOK, manifestBytes, nil), nil
					}
					if tc.roundTrip != nil {
						return tc.roundTrip(r)
					}
					t.Errorf("unexpected HTTP request to %s", r.URL.String())
					return httpResp(http.StatusInternalServerError, nil, nil), nil
				}),
			}

			dest := filepath.Join(t.TempDir(), "go-install")
			err := installGoWith(client, goManifestURL, dest, "1.27.4", tc.maxBytes)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}

			// Neither dest nor the symlink target should have been touched.
			if fileExists(filepath.Join(dest, "canary.txt")) {
				t.Fatalf("archive was extracted despite error")
			}
			gotSentinel, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotSentinel) != sentinel {
				t.Fatalf("symlink target modified: got %q, want %q", string(gotSentinel), sentinel)
			}
		})
	}
}

func TestInstallGoAllowedRedirectsAndPrivateTemp(t *testing.T) {
	tgzBytes, goodSHA := makeTarGz(t, map[string]string{
		"bin/go": "#!/bin/sh\necho ok\n",
	})

	for _, cdnHost := range []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"} {
		t.Run(cdnHost, func(t *testing.T) {
			tmpDir := t.TempDir()
			t.Setenv("TMPDIR", tmpDir)

			target := filepath.Join(t.TempDir(), "symlink_target.txt")
			const sentinel = "keep-me-intact\n"
			if err := os.WriteFile(target, []byte(sentinel), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(tmpDir, "go.tgz")); err != nil {
				t.Fatal(err)
			}

			downloadURL := "https://github.com/actions/go-versions/releases/download/1.27.4/go.tar.gz"
			redirectURL := "https://" + cdnHost + "/asset/go.tar.gz"
			manifestBytes := makeManifestJSON(t, downloadURL, goodSHA)

			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.String() {
					case goManifestURL:
						return httpResp(http.StatusOK, manifestBytes, nil), nil
					case downloadURL:
						return httpResp(http.StatusFound, nil, map[string]string{
							"Location": redirectURL,
						}), nil
					case redirectURL:
						return httpResp(http.StatusOK, tgzBytes, nil), nil
					default:
						t.Fatalf("unexpected request: %s", r.URL.String())
						return nil, nil
					}
				}),
			}

			dest := filepath.Join(t.TempDir(), "go-install")
			if err := installGoWith(client, goManifestURL, dest, "1.27.4", maxGoArchive); err != nil {
				t.Fatalf("installGoWith failed: %v", err)
			}

			// Verify extracted file exists.
			got, err := os.ReadFile(filepath.Join(dest, "bin", "go"))
			if err != nil {
				t.Fatalf("expected extracted bin/go: %v", err)
			}
			if string(got) != "#!/bin/sh\necho ok\n" {
				t.Fatalf("unexpected extracted content: %q", string(got))
			}

			// Verify predictable $TMPDIR/go.tgz symlink target was untouched.
			gotSentinel, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotSentinel) != sentinel {
				t.Fatalf("symlink target modified: got %q, want %q", string(gotSentinel), sentinel)
			}

			// Verify private temp dir was cleaned up.
			entries, err := os.ReadDir(tmpDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "rkb-go-") {
					t.Fatalf("leftover temp dir %q not cleaned up", e.Name())
				}
			}
		})
	}
}

func TestBuildGoProxyIgnoresPredictableTempAndUsesPrivateDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake git requires Unix")
	}

	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	// Plant a canary in the old predictable temp path $TMPDIR/go-mirror-src/text@v0.14.0.
	canaryDir := filepath.Join(tmpDir, "go-mirror-src", "text@v0.14.0")
	if err := os.MkdirAll(canaryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canaryDir, "go.mod"), []byte("module golang.org/x/text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canaryDir, "canary.txt"), []byte("poisoned\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sumFile := filepath.Join(t.TempDir(), "go.sum")
	if err := os.WriteFile(sumFile, []byte("golang.org/x/text v0.14.0 h1:fakehash=\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Part 1: When git clone fails, buildGoProxy must NOT fall back to $TMPDIR/go-mirror-src.
	t.Run("does not package pre-existing predictable dir when clone fails", func(t *testing.T) {
		fakeBin := t.TempDir()
		fakeGit := filepath.Join(fakeBin, "git")
		if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBin)

		out := filepath.Join(t.TempDir(), "goproxy")
		if err := buildGoProxy(out, []string{sumFile}); err == nil {
			t.Fatalf("expected error when git clone fails, got nil")
		}
		zipPath := filepath.Join(out, "golang.org", "x", "text", "@v", "v0.14.0.zip")
		if fileExists(zipPath) {
			t.Fatalf("unexpected zip created from pre-existing predictable temp dir: %s", zipPath)
		}
	})

	// Part 2: When git clone succeeds, it clones into a private rkb-goproxy-* dir (0700)
	// and cleans it up afterward.
	t.Run("clones into private temp dir and cleans up", func(t *testing.T) {
		fakeBin := t.TempDir()
		recordedDest := filepath.Join(t.TempDir(), "clone-dest.txt")
		fakeGit := filepath.Join(fakeBin, "git")
		script := `#!/bin/sh
if [ "$1" = "clone" ]; then
  # last arg is destination directory
  for dest in "$@"; do :; done
  printf '%s' "$dest" > "` + recordedDest + `"
  mkdir -p "$dest"
  printf 'module golang.org/x/text\n' > "$dest/go.mod"
  printf 'clean-cloned-content\n' > "$dest/clean.txt"
  exit 0
fi
if [ "$1" = "-C" ]; then
  echo "2026-01-01T00:00:00Z"
  exit 0
fi
exit 0
`
		if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

		out := filepath.Join(t.TempDir(), "goproxy")
		if err := buildGoProxy(out, []string{sumFile}); err != nil {
			t.Fatalf("buildGoProxy failed: %v", err)
		}

		destBytes, err := os.ReadFile(recordedDest)
		if err != nil {
			t.Fatalf("fake git was not invoked: %v", err)
		}
		cloneParent := filepath.Dir(string(destBytes))
		if filepath.Base(cloneParent) == "go-mirror-src" || !strings.HasPrefix(filepath.Base(cloneParent), "rkb-goproxy-") {
			t.Fatalf("expected private rkb-goproxy-* parent dir, got %q", cloneParent)
		}

		// Verify the private work dir was removed after buildGoProxy returned.
		if dirExists(cloneParent) {
			t.Fatalf("private temp dir %q was not cleaned up", cloneParent)
		}

		// Verify the zip contains clean.txt and NOT canary.txt.
		zipPath := filepath.Join(out, "golang.org", "x", "text", "@v", "v0.14.0.zip")
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("open module zip: %v", err)
		}
		defer func() { _ = zr.Close() }()
		var sawClean bool
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, "canary.txt") {
				t.Fatalf("module zip contains poisoned canary file %q", f.Name)
			}
			if strings.HasSuffix(f.Name, "clean.txt") {
				sawClean = true
			}
		}
		if !sawClean {
			t.Fatalf("module zip missing expected clean.txt")
		}
	})
}
