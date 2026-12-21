package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// kbcheck: knowledge.json must not carry figures that Claims.tex doesn't, and
// knowledge-base Stack fields and bank profile chunk counts must stay within
// Vani's kbsync.ParseStack / semantic.MaxProfileChunks contracts.
// Every number with a unit (%, ×, ms, µs, s, GB, MB, tok/s, k) in project
// text and ecosystem.measured is compared against all Claims.tex values;
// unmatched ones are drift: register them (with source + check) or reword.

// Mirror of internal/kbsync/tags.go and internal/semantic/semantic.go + profile.go.
const (
	kbMaxStackBytes        = 2048
	kbMaxSkills            = 32
	kbMaxSkillNameBytes    = 64
	kbMaxProfileChunks     = 512
	kbMaxProfileChunkBytes = 1024
	kbSkillsPerChunk       = 12
)

var (
	reKBFig       = regexp.MustCompile(`[-−+]?\d[\d,]*(?:\.\d+)?\s?(?:%|×|x\b|ms\b|µs\b|us\b|s\b|GB\b|MB\b|KB\b|tok/s|tokens/s|GFLOP/s|k\b|pp\b)`)
	reKBYearToken = regexp.MustCompile(`^\d{4}(\s*[–—-]\s*\d{2,4})?$`)
)

func collectStrings(v any, path string, out map[string][]string) {
	switch t := v.(type) {
	case string:
		out[path] = append(out[path], t)
	case []any:
		for _, x := range t {
			collectStrings(x, path, out)
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			collectStrings(t[k], path, out)
		}
	}
}

// parseKBStack mirrors internal/kbsync.ParseStack so rkb kbcheck flags any
// Stack field that semantic.ProfileFromBank would silently skip.
func parseKBStack(stack string) ([]string, error) {
	if len(stack) > kbMaxStackBytes {
		return nil, fmt.Errorf("stack is %d bytes, over %d", len(stack), kbMaxStackBytes)
	}
	if !utf8.ValidString(stack) {
		return nil, fmt.Errorf("stack is not valid UTF-8")
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(plainText(stack), func(r rune) bool { return r == ',' || r == ';' }) {
		name := strings.TrimSpace(part)
		if name == "" || reKBYearToken.MatchString(name) {
			continue
		}
		if strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("a stack skill has a control character")
		}
		if len(name) > kbMaxSkillNameBytes {
			return nil, fmt.Errorf("stack skill %q is over %d bytes", truncate(name, 40), kbMaxSkillNameBytes)
		}
		key := strings.ToLower(strings.Join(strings.Fields(name), " "))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
		if len(out) > kbMaxSkills {
			return nil, fmt.Errorf("stack has more than %d skills", kbMaxSkills)
		}
	}
	return out, nil
}

func kbTruncBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// checkKBProfile validates Stack syntax across knowledge.json projects and
// bank.json entries, and counts unique profile chunks against kbMaxProfileChunks
// (mirroring internal/semantic.ProfileFromBank).
func checkKBProfile(kb map[string]any, bank *Bank) (stackIssues []string, chunkCount, overflow int) {
	if ps, ok := kb["projects"].([]any); ok {
		for i, p := range ps {
			pm, _ := p.(map[string]any)
			title, _ := pm["title"].(string)
			if title == "" {
				title = fmt.Sprintf("#%d", i+1)
			}
			if raw, has := pm["stack"]; has {
				s, ok := raw.(string)
				if !ok {
					stackIssues = append(stackIssues, fmt.Sprintf("project %s: stack is not a string", title))
				} else if _, err := parseKBStack(s); err != nil {
					stackIssues = append(stackIssues, fmt.Sprintf("project %s: %v", title, err))
				}
			}
		}
	}
	if bank == nil {
		return stackIssues, 0, 0
	}
	ids := sortedKeys(bank.Entries)
	var skills []string
	skillSeen := map[string]bool{}
	for _, id := range ids {
		e := bank.Entries[id]
		if e == nil {
			continue
		}
		terms, err := parseKBStack(e.Stack)
		if err != nil {
			stackIssues = append(stackIssues, fmt.Sprintf("bank entry %s: %v", id, err))
			continue
		}
		for _, t := range terms {
			t = strings.Join(strings.Fields(t), " ")
			if k := strings.ToLower(t); t != "" && !skillSeen[k] {
				skillSeen[k] = true
				skills = append(skills, t)
			}
		}
	}
	seen := map[string]bool{}
	add := func(label, text string) {
		text = kbTruncBytes(text, kbMaxProfileChunkBytes)
		if text == "" || label == "" {
			return
		}
		k := strings.ToLower(text)
		if seen[k] {
			return
		}
		seen[k] = true
		chunkCount++
	}
	for i := 0; i < len(skills); i += kbSkillsPerChunk {
		j := min(i+kbSkillsPerChunk, len(skills))
		add("skills", "Skills: "+strings.Join(skills[i:j], ", "))
	}
	for _, id := range ids {
		e := bank.Entries[id]
		if e == nil {
			continue
		}
		title := kbTruncBytes(strings.Join(strings.Fields(plainText(e.Title)), " "), 160)
		label := title
		if label == "" {
			label = "experience"
		}
		add(label, title)
		for _, bid := range e.Bullets {
			bl, ok := bank.Bullets[bid]
			if !ok || bl == nil {
				continue
			}
			clean := strings.Join(strings.Fields(plainText(tokenRe.ReplaceAllString(bl.Text, ""))), " ")
			if len(strings.Fields(clean)) >= 3 {
				add(label, clean)
			}
		}
	}
	if chunkCount > kbMaxProfileChunks {
		overflow = chunkCount - kbMaxProfileChunks
	}
	return stackIssues, chunkCount, overflow
}

type kbCheckResult struct {
	Unmatched   int
	Total       int
	StackIssues []string
	ChunkCount  int
	Overflow    int
}

func runKBCheck(w io.Writer, kb map[string]any, vals []string, bank *Bank) kbCheckResult {
	texts := map[string][]string{}
	if ps, ok := kb["projects"].([]any); ok {
		for _, p := range ps {
			pm, _ := p.(map[string]any)
			title, _ := pm["title"].(string)
			collectStrings(pm, "project "+title, texts)
		}
	}
	if eco, ok := kb["ecosystem"].(map[string]any); ok {
		collectStrings(eco["measured"], "ecosystem.measured", texts)
	}
	unmatched, total := 0, 0
	for _, where := range sortedKeys(texts) {
		var miss []string
		for _, t := range texts[where] {
			for _, loc := range reKBFig.FindAllStringIndex(t, -1) {
				f := t[loc[0]:loc[1]]
				if loc[0] > 0 && t[loc[0]-1] >= '0' && t[loc[0]-1] <= '9' {
					f = strings.TrimLeft(f, "-−+")
				}
				total++
				ok := false
				for _, v := range vals {
					if containsNumber(v, f) {
						ok = true
						break
					}
				}
				if !ok {
					miss = append(miss, strings.TrimSpace(f))
				}
			}
		}
		if len(miss) > 0 {
			unmatched += len(miss)
			fmt.Fprintf(w, "%-40s %d unregistered: %s\n", truncate(where, 40), len(miss), strings.Join(uniq(miss), ", "))
		}
	}
	fmt.Fprintf(w, "\n%d of %d figures in knowledge.json have no matching Claims.tex value\n", unmatched, total)

	stackIssues, chunkCount, overflow := checkKBProfile(kb, bank)
	for _, issue := range stackIssues {
		fmt.Fprintf(w, "WARN stack: %s\n", issue)
	}
	if overflow > 0 {
		fmt.Fprintf(w, "WARN profile: bank yields %d chunks, exceeding MaxProfileChunks (%d) by %d\n", chunkCount, kbMaxProfileChunks, overflow)
	}
	return kbCheckResult{
		Unmatched:   unmatched,
		Total:       total,
		StackIssues: stackIssues,
		ChunkCount:  chunkCount,
		Overflow:    overflow,
	}
}

func cmdKBCheck(a *args) {
	claims := parseClaims()
	var vals []string
	for _, c := range claims {
		vals = append(vals, c.Value)
	}
	var kb map[string]any
	b, err := os.ReadFile(a.get("knowledge", inRoot(cfg.KnowledgeJSON)))
	if err != nil {
		die("%v", err)
	}
	if err := json.Unmarshal(b, &kb); err != nil {
		die("knowledge.json: %v", err)
	}
	var bank *Bank
	if explicit := a.get("bank", ""); explicit != "" {
		bank = loadBank(explicit)
	} else if cfg.Bank != "" {
		if bp := inRoot(cfg.Bank); fileExists(bp) {
			bank = loadBank(bp)
		}
	}
	res := runKBCheck(os.Stdout, kb, vals, bank)
	if a.bools["strict"] && (res.Unmatched > 0 || len(res.StackIssues) > 0 || res.Overflow > 0) {
		os.Exit(1)
	}
}

// containsNumber: the KB figure's number appears (to its precision) in a claim value.
func containsNumber(value, fig string) bool {
	fn := numbersIn(fig)
	if len(fn) == 0 {
		return true
	}
	f0 := strings.TrimPrefix(fn[0], "-")
	for _, v := range numbersIn(value) {
		v0 := strings.TrimPrefix(v, "-")
		if numEq(fn[0], v, 1) || numEq(v, fn[0], 1) || numEq(f0, v0, 1) || numEq(v0, f0, 1) {
			return true
		}
	}
	return false
}

func uniq(xs []string) []string {
	var out []string
	for _, x := range xs {
		out = appendUniq(out, x)
	}
	return out
}
