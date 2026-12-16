package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/track"
)

// maxTargetSummaryBytes bounds target_summary written via `vani config target-summary --set`;
// maxIdentifyingWordsInput bounds the stdin read for --set-words.
const (
	maxTargetSummaryBytes    = 4096
	maxTargetSummaryInput    = 4 * maxTargetSummaryBytes
	maxIdentifyingWordsInput = 64 << 10
)

// targetSummaryInput is where `vani config target-summary --set` / `--set-words`
// reads stdin. Tests replace it.
var targetSummaryInput io.Reader = os.Stdin

// targetSummaryReply is the one JSON object `vani config target-summary` writes.
// It never echoes the contents of identifying-words.txt.
type targetSummaryReply struct {
	TargetSummary           string `json:"target_summary"`
	MaxBytes                int    `json:"max_bytes"`
	IdentifyingWordsPath    string `json:"identifying_words_path"`
	IdentifyingWordsOK      bool   `json:"identifying_words_ok"`
	IdentifyingWordsMissing bool   `json:"identifying_words_missing,omitempty"`
	IdentifyingWordsReason  string `json:"identifying_words_reason,omitempty"`
	failure
}

// cmdConfigTargetSummary prints the config's target_summary and the status of
// its identifying-words guard. With --set it replaces target_summary from stdin
// (empty clears it) after checking checkPromptSummary. With --set-words it
// merges the one-term-per-line entries from stdin into <tracks_dir>/identifying-words.txt
// (--replace overwrites it instead) with mode 0600 without echoing the terms.
func (e *env) cmdConfigTargetSummary(args []string) error {
	fs := e.newFlags("config target-summary")
	set := fs.Bool("set", false, "replace target_summary with stdin (empty clears it) and save the config")
	setWords := fs.Bool("set-words", false, "merge the terms on stdin (one per line) into identifying-words.txt, mode 0600")
	replace := fs.Bool("replace", false, "with --set-words: replace the whole identifying-words.txt instead of merging")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *replace && !*setWords {
		return usagef("config target-summary: --replace only applies to --set-words")
	}
	if *set && *setWords {
		return usagef("config target-summary: --set and --set-words cannot be used together")
	}
	reply, err := e.targetSummaryOp(*set, *setWords, *replace)
	return e.reply(true, &reply, err, nil)
}

func (e *env) targetSummaryOp(set, setWords, replace bool) (targetSummaryReply, error) {
	if setWords {
		raw, err := io.ReadAll(io.LimitReader(targetSummaryInput, maxIdentifyingWordsInput+1))
		if err != nil {
			return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, fmt.Errorf("config target-summary: read stdin: %w", err)
		}
		if len(raw) > maxIdentifyingWordsInput {
			return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, fmt.Errorf("config target-summary: identifying words input larger than %d bytes", maxIdentifyingWordsInput)
		}
		cfg, err := e.loadConfigUnchecked()
		if err != nil {
			return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, err
		}
		if err := writeIdentifyingWords(cfg, e.stateDir, string(raw), replace); err != nil {
			return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, err
		}
		return e.buildTargetSummaryReply(cfg), nil
	}
	if !set {
		cfg, err := e.loadConfigUnchecked()
		if err != nil {
			return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, err
		}
		return e.buildTargetSummaryReply(cfg), nil
	}
	raw, err := io.ReadAll(io.LimitReader(targetSummaryInput, maxTargetSummaryInput+1))
	if err != nil {
		return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, fmt.Errorf("config target-summary: read stdin: %w", err)
	}
	if len(raw) > maxTargetSummaryInput {
		return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, fmt.Errorf("config target-summary: input larger than %d bytes", maxTargetSummaryInput)
	}
	summary := strings.TrimSpace(string(raw))
	if len(summary) > maxTargetSummaryBytes {
		return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, fmt.Errorf("config target-summary: summary exceeds %d bytes", maxTargetSummaryBytes)
	}
	var updated config.Config
	if err := e.updateConfig(func(c *config.Config) error {
		c.TargetSummary = summary
		if err := checkPromptSummary(*c, e.stateDir, false); err != nil {
			return err
		}
		updated = *c
		return nil
	}); err != nil {
		return targetSummaryReply{MaxBytes: maxTargetSummaryBytes}, err
	}
	return e.buildTargetSummaryReply(updated), nil
}

func (e *env) buildTargetSummaryReply(cfg config.Config) targetSummaryReply {
	dir := track.Dir(cfg, e.stateDir)
	wordsPath := filepath.Join(dir, track.WordsFile)
	reply := targetSummaryReply{
		TargetSummary:        cfg.TargetSummary,
		MaxBytes:             maxTargetSummaryBytes,
		IdentifyingWordsPath: wordsPath,
	}
	w, err := track.LoadWords(dir)
	if err != nil {
		reply.IdentifyingWordsReason = oneLine(err.Error(), 300)
		return reply
	}
	if !w.Personal {
		reply.IdentifyingWordsMissing = w.Missing
		if w.Missing {
			reply.IdentifyingWordsReason = fmt.Sprintf("%s does not exist at %s", track.WordsFile, wordsPath)
		} else {
			reply.IdentifyingWordsReason = fmt.Sprintf("%s has no terms at %s", track.WordsFile, wordsPath)
		}
		return reply
	}
	if !track.Blank(cfg.TargetSummary) {
		if err := checkPromptSummary(cfg, e.stateDir, false); err != nil {
			reply.IdentifyingWordsReason = oneLine(err.Error(), 300)
			return reply
		}
	}
	reply.IdentifyingWordsOK = true
	return reply
}

// writeIdentifyingWords adds the terms in raw (one per line, # starts a
// comment) to <tracks_dir>/identifying-words.txt with owner-only permissions
// (0600). Existing terms are kept and a term already listed, in any letter case,
// is not added twice; replace drops the existing terms instead. An existing list
// that cannot be read is never overwritten by a merge (fail closed). The result
// is parsed by track.LoadWords before it replaces the file, so a list the
// checker would refuse is never written. Terms are never echoed into errors.
func writeIdentifyingWords(cfg config.Config, stateDir, raw string, replace bool) error {
	dir := track.Dir(cfg, stateDir)
	var terms []string
	seen := map[string]bool{}
	add := func(t string) {
		if k := strings.ToLower(t); !seen[k] {
			seen[k] = true
			terms = append(terms, t)
		}
	}
	if !replace {
		w, err := track.LoadWords(dir)
		if err != nil {
			return fmt.Errorf("identifying-words: the existing list cannot be read, so it was not changed: %w", err)
		}
		for _, t := range w.OwnerTerms() {
			add(t)
		}
	}
	given := 0
	for _, part := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(part)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		given++
		add(line)
	}
	if given == 0 {
		return fmt.Errorf("identifying-words: at least one non-empty term is required")
	}
	body := "# Identifying terms kept out of model prompts (one per line)\n" + strings.Join(terms, "\n") + "\n"
	if err := checkWordsBody(body); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("identifying-words: create directory: %w", err)
	}
	path := filepath.Join(dir, track.WordsFile)
	if err := atomicfile.Write(path, []byte(body)); err != nil {
		return fmt.Errorf("identifying-words: write %s: %w", path, err)
	}
	return nil
}

// checkWordsBody parses body with track.LoadWords in a scratch directory, so
// the limits and the encoding rules are the checker's own, not a copy.
func checkWordsBody(body string) error {
	tmp, err := os.MkdirTemp("", "vani-words-")
	if err != nil {
		return fmt.Errorf("identifying-words: check the list: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.WriteFile(filepath.Join(tmp, track.WordsFile), []byte(body), 0o600); err != nil {
		return fmt.Errorf("identifying-words: check the list: %w", err)
	}
	if _, err := track.LoadWords(tmp); err != nil {
		return fmt.Errorf("identifying-words: the list would not be accepted: %w", err)
	}
	return nil
}
