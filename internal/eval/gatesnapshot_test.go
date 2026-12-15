package eval

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestGateSnapshotStripsFreeTextAndRawKeys(t *testing.T) {
	rawKey := posting.Key("gh:secret-employer-slug:987654")
	in := jobinsight.Inputs{
		RoleFit: jobinsight.Slot{
			Value:         "strong_fit",
			Answered:      true,
			P:             0.91,
			HasP:          true,
			Backend:       "d1-ultra",
			ShadowBackend: "local-shadow",
		},
		DomainFit: jobinsight.Slot{
			Value:    "free-text-injection-should-vanish",
			Answered: true,
			P:        0.5,
			HasP:     true,
			Backend:  "spaces and personal notes Jordan Rivera",
		},
		Seniority: jobinsight.Slot{
			Value:    "staff",
			Answered: true,
			P:        0.82,
			HasP:     true,
			Backend:  "d1-ultra",
		},
		Coverage:    84.5,
		HasCoverage: true,
		Semantic:    0.79,
		HasSemantic: true,
		AgeKnown:    true,
		AgeDays:     3,
		Penalties: []jobinsight.Penalty{
			{
				Name: "sponsorship",
				Slot: jobinsight.Slot{
					Value:    "requires_h1b_transfer_secret_rule_value",
					Answered: true,
					P:        0.7,
					HasP:     true,
					Backend:  "d1-ultra",
				},
			},
			{
				Name: "personal_note_slot",
				Slot: jobinsight.Slot{Value: "Jordan Rivera", Answered: true},
			},
		},
	}

	snap, err := BuildGateSnapshot([]GateSnapshotSource{
		{
			Key:        rawKey,
			WouldApply: "yes",
			Source:     "decile:10",
			PSelect:    0.1,
			Mark:       "saved",
			Inputs:     in,
		},
		{
			Key:        posting.Key("lv:another-company:111"),
			WouldApply: "no",
			Source:     "free text note about Jordan Rivera",
			PSelect:    0.2,
			Mark:       "custom personal mark",
			Inputs:     jobinsight.Inputs{},
		},
	}, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildGateSnapshot: %v", err)
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	text := string(raw)

	forbidden := []string{
		"secret-employer-slug",
		"987654",
		"another-company",
		"free-text-injection",
		"Jordan Rivera",
		"requires_h1b_transfer_secret_rule_value",
		"personal_note_slot",
		"custom personal mark",
	}
	for _, bad := range forbidden {
		if strings.Contains(text, bad) {
			t.Errorf("snapshot leaked forbidden substring %q:\n%s", bad, text)
		}
	}

	// Verify hashed key and valid numeric features survived.
	wantHash := HashPostingKey(rawKey)
	if !strings.Contains(text, wantHash) {
		t.Errorf("snapshot missing expected key_sha256 %s", wantHash)
	}

	// Write outside git repo and round-trip read.
	outPath := filepath.Join(t.TempDir(), "snapshot.json")
	if err := WriteGateSnapshot(outPath, snap); err != nil {
		t.Fatalf("WriteGateSnapshot(%s): %v", outPath, err)
	}
	loaded, err := ReadGateSnapshot(outPath)
	if err != nil {
		t.Fatalf("ReadGateSnapshot: %v", err)
	}
	if len(loaded.Rows) != 2 {
		t.Fatalf("loaded %d rows, want 2", len(loaded.Rows))
	}
}

func TestWriteGateSnapshotRefusesInsideGitRepo(t *testing.T) {
	fakeRepo := t.TempDir()
	if err := os.Mkdir(filepath.Join(fakeRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	snap, err := BuildGateSnapshot([]GateSnapshotSource{
		{Key: "gh:acme:1", WouldApply: "yes", Source: "decile:10", PSelect: 0.1},
	}, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	// Direct path inside git repo
	target := filepath.Join(fakeRepo, "testdata", "snapshot.json")
	err = WriteGateSnapshot(target, snap)
	if !errors.Is(err, ErrInsideGitRepo) {
		t.Fatalf("WriteGateSnapshot inside git repo: got %v, want ErrInsideGitRepo", err)
	}

	// Symlink outside git repo pointing inside git repo
	outside := t.TempDir()
	linkDir := filepath.Join(outside, "link")
	if err := os.Symlink(fakeRepo, linkDir); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	err = WriteGateSnapshot(filepath.Join(linkDir, "snapshot.json"), snap)
	if !errors.Is(err, ErrInsideGitRepo) {
		t.Fatalf("WriteGateSnapshot via symlink into git repo: got %v, want ErrInsideGitRepo", err)
	}
}

// TestNoOwnerSnapshotsInTestdata guards against accidentally committing any
// local owner replay snapshot or baseline file under any testdata/ directory.
func TestNoOwnerSnapshotsInTestdata(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("could not locate repo root at %s: %v", repoRoot, err)
	}
	err = filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".deps" || name == "node_modules" || name == "tmp" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(repoRoot, path)
		norm := filepath.ToSlash(rel)
		if !strings.Contains(norm, "/testdata/") && !strings.HasPrefix(norm, "testdata/") {
			return nil
		}
		lower := strings.ToLower(d.Name())
		for _, pat := range []string{"owner_snapshot", "owner-snapshot", "gate_baseline", "gate-baseline", "eval-gate-snapshot", "eval-gate-baseline"} {
			if strings.Contains(lower, pat) {
				t.Errorf("forbidden owner snapshot/baseline file in testdata: %s", norm)
			}
		}
		if strings.HasSuffix(lower, ".json") {
			if data, rerr := os.ReadFile(path); rerr == nil {
				if strings.Contains(string(data), GateSnapshotKind) {
					t.Errorf("committed testdata file %s contains %s schema", norm, GateSnapshotKind)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo testdata: %v", err)
	}
}
