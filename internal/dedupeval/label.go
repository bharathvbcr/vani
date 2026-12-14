package dedupeval

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

const (
	maxInputLine     = 4096
	maxDiffLines     = 24
	maxDiffLineRunes = 160
)

// LabelSessionResult summarizes an interactive labeling session.
type LabelSessionResult struct {
	Labeled int
	Queued  int
	Quit    bool
}

// Label walks unlabeled drawn pairs from store.TextDir()/drawn.jsonl, displays
// sanitized metadata and a bounded description diff, prompts for a verdict
// (duplicate, distinct, sibling, skip, or quit), and persists only hash-keyed
// LabelEntry records to store.LabelDir()/labels.jsonl.
func Label(in io.Reader, out io.Writer, store *Store, maxN int) (LabelSessionResult, error) {
	if store == nil {
		return LabelSessionResult{}, fmt.Errorf("dedupeval: store is required")
	}
	if maxN < 1 || maxN > MaxBatch {
		return LabelSessionResult{}, fmt.Errorf("dedupeval: label batch %d must be within 1..%d", maxN, MaxBatch)
	}
	// Fail closed immediately if the target label file is unsafe or malformed.
	_, existing, err := store.LoadLabels()
	if err != nil {
		return LabelSessionResult{}, err
	}
	drawn, err := store.LoadDrawn()
	if err != nil {
		return LabelSessionResult{}, err
	}
	var queue []DrawnPair
	for _, dp := range drawn {
		if _, done := existing[dp.PairID]; done {
			continue
		}
		queue = append(queue, dp)
		if len(queue) >= maxN {
			break
		}
	}
	if len(queue) == 0 {
		fmt.Fprintln(out, "nothing to label: no unlabeled drawn pairs (run `vani dedup-eval draw` first)")
		return LabelSessionResult{}, nil
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 1024), maxInputLine)
	res := LabelSessionResult{Queued: len(queue)}

	for i, dp := range queue {
		snapA, err := store.LoadSnapshot(dp.HashA)
		if err != nil {
			return res, fmt.Errorf("pair %s (A): %w", dp.PairID, err)
		}
		snapB, err := store.LoadSnapshot(dp.HashB)
		if err != nil {
			return res, fmt.Errorf("pair %s (B): %w", dp.PairID, err)
		}
		if err := showPairCard(out, i+1, len(queue), dp, snapA, snapB); err != nil {
			return res, err
		}
		verdict, quit, err := askVerdict(sc, out)
		if err != nil {
			return res, err
		}
		if quit {
			res.Quit = true
			fmt.Fprintf(out, "Stopped; %d pair(s) labeled.\n", res.Labeled)
			return res, nil
		}
		entry := LabelEntry{
			V:       SchemaVersion,
			PairID:  dp.PairID,
			HashA:   dp.HashA,
			HashB:   dp.HashB,
			Stratum: dp.Stratum,
			Verdict: verdict,
		}
		if err := store.PutLabel(entry); err != nil {
			return res, err
		}
		res.Labeled++
	}
	fmt.Fprintf(out, "Done; %d pair(s) labeled.\n", res.Labeled)
	return res, nil
}

func showPairCard(out io.Writer, idx, total int, dp DrawnPair, a, b PostingSnapshot) error {
	fmt.Fprintf(out, "\n=== Pair %d/%d  [%s]  id=%s ===\n", idx, total, dp.Stratum, dp.PairID)
	fmt.Fprintf(out, "  A  Company : %s\n", sanitizeTerminal(a.Company, false))
	fmt.Fprintf(out, "  B  Company : %s\n", sanitizeTerminal(b.Company, false))
	fmt.Fprintf(out, "  A  Title   : %s\n", sanitizeTerminal(a.Title, false))
	fmt.Fprintf(out, "  B  Title   : %s\n", sanitizeTerminal(b.Title, false))
	fmt.Fprintf(out, "  A  Location: %s%s\n", sanitizeTerminal(a.Location, false), remoteTag(a.Remote))
	fmt.Fprintf(out, "  B  Location: %s%s\n", sanitizeTerminal(b.Location, false), remoteTag(b.Remote))
	fmt.Fprintf(out, "  A  Host    : %s\n", sanitizeTerminal(hostLabel(a), false))
	fmt.Fprintf(out, "  B  Host    : %s\n", sanitizeTerminal(hostLabel(b), false))
	fmt.Fprintln(out, "  Description diff (bounded):")
	for _, line := range FormatDescriptionDiff(a.Description, b.Description, maxDiffLines) {
		fmt.Fprintf(out, "    %s\n", line)
	}
	return nil
}

func remoteTag(remote bool) string {
	if remote {
		return " (remote)"
	}
	return ""
}

func hostLabel(s PostingSnapshot) string {
	if h := URLHost(s.URL); h != "" {
		return h
	}
	if s.SourceHost != "" {
		return s.SourceHost
	}
	return string(s.ATS)
}

func askVerdict(sc *bufio.Scanner, out io.Writer) (verdict string, quit bool, err error) {
	fmt.Fprintln(out, "\nVerdict:")
	fmt.Fprintln(out, "  1) duplicate (same role & place)   2) distinct (different jobs)")
	fmt.Fprintln(out, "  3) sibling (same role, diff place) s) skip   q) quit")
	for {
		fmt.Fprint(out, "verdict> ")
		if !sc.Scan() {
			if serr := sc.Err(); serr != nil {
				return "", false, fmt.Errorf("dedupeval: read input: %w", serr)
			}
			return "", true, nil
		}
		ans := strings.ToLower(strings.TrimSpace(sc.Text()))
		switch ans {
		case "1", "d", "dup", VerdictDuplicate:
			return VerdictDuplicate, false, nil
		case "2", "n", "dist", VerdictDistinct:
			return VerdictDistinct, false, nil
		case "3", "b", "sib", VerdictSibling:
			return VerdictSibling, false, nil
		case "s", VerdictSkip:
			return VerdictSkip, false, nil
		case "q", "quit":
			return "", true, nil
		default:
			fmt.Fprintln(out, "Not an option; enter 1 (duplicate), 2 (distinct), 3 (sibling), s (skip), or q (quit).")
		}
	}
}

// FormatDescriptionDiff produces a compact, bounded line-oriented diff between
// two sanitized descriptions for terminal review.
func FormatDescriptionDiff(descA, descB string, maxLines int) []string {
	linesA := splitCleanLines(descA)
	linesB := splitCleanLines(descB)
	setA := make(map[string]bool, len(linesA))
	setB := make(map[string]bool, len(linesB))
	for _, l := range linesA {
		setA[l] = true
	}
	for _, l := range linesB {
		setB[l] = true
	}

	var out []string
	push := func(prefix, text string) bool {
		if len(out) >= maxLines {
			return false
		}
		out = append(out, prefix+truncateRunes(text, maxDiffLineRunes))
		return true
	}

	common := 0
	for _, l := range linesA {
		if setB[l] {
			common++
			if common <= 4 {
				push("  ", l)
			}
		}
	}
	if common > 4 {
		push("  ", fmt.Sprintf("... (%d more shared lines)", common-4))
	}
	onlyA := 0
	for _, l := range linesA {
		if !setB[l] {
			onlyA++
			if !push("- ", l) {
				break
			}
		}
	}
	onlyB := 0
	for _, l := range linesB {
		if !setA[l] {
			onlyB++
			if !push("+ ", l) {
				break
			}
		}
	}
	if len(out) == 0 {
		out = append(out, "(no description lines)")
	}
	return out
}

func splitCleanLines(s string) []string {
	s = sanitizeTerminal(s, true)
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-3]) + "..."
}
