package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// heldoutExportPath is where the owner-labelled keys and text hashes go by
// default: under Vani's state dir, never inside another repository.
func (e *env) heldoutExportPath() string {
	return filepath.Join(e.stateDir, "export", "heldout", "owner_labels.jsonl")
}

// cmdExport is `vani export heldout`, `vani export posting-fingerprints`,
// `vani export pooled-vectors`, or `vani export dedup-replay`.
func (e *env) cmdExport(args []string) error {
	const want = "export: want `export heldout`, `export posting-fingerprints`, `export pooled-vectors` or `export dedup-replay`"
	if len(args) == 0 {
		return usagef(want)
	}
	switch args[0] {
	case "heldout":
		return e.cmdExportHeldout(args)
	case "posting-fingerprints":
		return e.cmdExportPostingFingerprints(args)
	case "pooled-vectors":
		return e.cmdExportPooledVectors(args[1:])
	case "dedup-replay":
		return e.cmdExportDedupReplay(args[1:])
	default:
		return usagef(want)
	}
}

func (e *env) cmdExportHeldout(args []string) error {
	if len(args) == 0 || args[0] != "heldout" {
		return usagef("export: want `export heldout [--out PATH] [--labels DIR]`")
	}
	fs := e.newFlags("export heldout")
	out := fs.String("out", "", "output file (default: <state dir>/export/heldout/owner_labels.jsonl)")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	asJSON := e.jsonFlag(fs, `{"path","exported","missing"} on stdout`)
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = e.heldoutExportPath()
	}
	n, missing, err := e.exportHeldout(s, path)
	if err != nil {
		return err
	}
	if *asJSON {
		var err error
		if len(missing) > 0 {
			err = fmt.Errorf("export heldout: %d labelled posting(s) have no text and are not in the export", len(missing))
		}
		return e.reply(true, &heldoutReply{Path: path, Exported: n, Missing: nonNil(missing)}, err, nil)
	}
	fmt.Fprintf(e.stdout, "exported %d owner-labelled posting(s) to %s\n", n, path)
	if len(missing) > 0 {
		for _, k := range missing {
			fmt.Fprintf(e.stderr, "vani: no text for labelled posting %s; left out of the export\n", k)
		}
		return fmt.Errorf("export heldout: %d labelled posting(s) have no text and are not in the export", len(missing))
	}
	return nil
}

// cmdExportPostingFingerprints is `vani export posting-fingerprints [--out PATH]`.
// It writes qd-posting-heldout.v1 for the labelled postings. It does not
// change the owner_labels.jsonl export.
func (e *env) cmdExportPostingFingerprints(args []string) error {
	fs := e.newFlags("export posting-fingerprints")
	out := fs.String("out", "", "output file (default: <state dir>/export/heldout/signatures.json)")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	seed := fs.Uint64("seed", eval.DoorSeed, "MinHash seed")
	asJSON := e.jsonFlag(fs, `{"path","exported","missing"} on stdout`)
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = filepath.Join(e.stateDir, "export", "heldout", "signatures.json")
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	snap := ledger.Snapshot{Records: recs}
	raw, missing, err := eval.ExportLabelledFingerprints(s, func(k posting.Key) (string, bool) {
		r, ok := findRecord(snap, k)
		return r.Posting.Description, ok
	}, *seed)
	if err != nil {
		return err
	}
	// The count is read back from what is written, so it cannot disagree
	// with the file.
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("export posting-fingerprints: the export is not readable back: %w", err)
	}
	if err := eval.WriteDoorExport(path, raw); err != nil {
		return err
	}
	var missingErr error
	if len(missing) > 0 {
		missingErr = fmt.Errorf("export posting-fingerprints: %d labelled posting(s) have no text and are not in the export", len(missing))
	}
	if *asJSON {
		return e.reply(true, &heldoutReply{Path: path, Exported: len(doc.Entries), Missing: nonNil(missing)}, missingErr, nil)
	}
	fmt.Fprintf(e.stdout, "exported %d posting fingerprint(s) to %s\n", len(doc.Entries), path)
	for _, k := range missing {
		fmt.Fprintf(e.stderr, "vani: no text for labelled posting %s; left out of the export\n", k)
	}
	return missingErr
}

// heldoutReply is `vani export heldout --json`. Missing are the labelled keys
// with no text, left out of the export; any makes the reply a failure.
type heldoutReply struct {
	Path     string        `json:"path"`
	Exported int           `json:"exported"`
	Missing  []posting.Key `json:"missing"`
	failure
}

// exportHeldout writes the held-out export for s to path (atomically) and
// returns the row count and the labelled keys that had no usable text.
func (e *env) exportHeldout(s *eval.Store, path string) (int, []posting.Key, error) {
	recs, err := e.ledgerRecords()
	if err != nil {
		return 0, nil, err
	}
	snap := ledger.Snapshot{Records: recs}
	x, err := eval.ExportHeldoutLocked(path, s, func(k posting.Key) (string, bool) {
		r, ok := findRecord(snap, k)
		return r.Posting.Description, ok
	})
	if err != nil {
		return 0, nil, err
	}
	return x.Rows, x.Missing, nil
}

// reexportHeldout is the label store's AfterWrite hook: the export follows
// every newly written label. A failure is reported, never fatal, because the
// label itself has been saved; `vani export heldout` repeats it.
func (e *env) reexportHeldout(s *eval.Store) {
	defer func() {
		if r := recover(); r != nil {
			// Never print r: a panic value may carry posting text.
			fmt.Fprintln(e.stderr, "vani: held-out export panicked and was not updated; the label was saved")
		}
	}()
	_, missing, err := e.exportHeldout(s, e.heldoutExportPath())
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: held-out export not updated: %v\n", err)
		return
	}
	for _, k := range missing {
		fmt.Fprintf(e.stderr, "vani: no text for labelled posting %s; left out of the held-out export\n", k)
	}
}

// dedupReplayExportReply is `vani export dedup-replay --json`.
type dedupReplayExportReply struct {
	Path     string `json:"path"`
	Version  string `json:"version"`
	Days     int    `json:"days"`
	Postings int    `json:"postings"`
	Events   int    `json:"events"`
	failure
}

// cmdExportDedupReplay is `vani export dedup-replay --out PATH`: reads the
// local ledger and marks read-only, strips personal notes, annotations and PII,
// and writes a sanitized multi-day replay archive (dedup-replay.v1) for offline
// deduplication evaluation. It never modifies or writes inside the state dir.
func (e *env) cmdExportDedupReplay(args []string) error {
	fsFlags := e.newFlags("export dedup-replay")
	out := fsFlags.String("out", "", "output archive JSON file (required; must not be inside the state dir)")
	maxDays := fsFlags.Int("max-days", 30, "maximum number of days to export (1..365)")
	maxPostings := fsFlags.Int("max-postings", 500, "maximum number of distinct postings to export (1..10000)")
	keepCompanies := fsFlags.Bool("keep-companies", false, "keep raw company names instead of deterministic synthetic names")
	salt := fsFlags.String("salt", "", "deterministic anonymization salt (default: vani-dedup-replay-v1)")
	asJSON := e.jsonFlag(fsFlags, `{"path","version","days","postings","events"} on stdout`)
	if err := parse(fsFlags, args); err != nil {
		return err
	}
	switch {
	case *out == "":
		return usagef("export dedup-replay: --out is required")
	case *maxDays < 1 || *maxDays > pipeline.MaxReplayDays:
		return usagef("export dedup-replay: --max-days must be within 1..%d", pipeline.MaxReplayDays)
	case *maxPostings < 1 || *maxPostings > pipeline.MaxReplayPostings:
		return usagef("export dedup-replay: --max-postings must be within 1..%d", pipeline.MaxReplayPostings)
	case insideDir(*out, e.stateDir):
		return usagef("export dedup-replay: --out must not be inside the state dir (%s)", e.stateDir)
	}

	eventsPath := filepath.Join(e.stateDir, "ledger", "events.jsonl")
	events, torn, err := readLedgerEventsReadOnly(eventsPath)
	if err != nil {
		return fmt.Errorf("export dedup-replay: %w", err)
	}
	if torn {
		fmt.Fprintln(e.stderr, "vani: the ledger's last line is still being written; it is left out")
	}

	protected := map[posting.Key]bool{}
	if entries, mErr := marks.Read(filepath.Join(e.stateDir, "marks")); mErr == nil {
		for k := range entries {
			protected[k] = true
		}
	} else if !errors.Is(mErr, fs.ErrNotExist) {
		fmt.Fprintf(e.stderr, "vani: could not read marks (exporting without protected flags): %v\n", mErr)
	}

	arch, err := pipeline.SanitizeLedgerForReplay(events, pipeline.SanitizeReplayOptions{
		Salt:               *salt,
		Description:        "Sanitized multi-day ledger replay archive exported locally by vani export dedup-replay.",
		MaxDays:            *maxDays,
		MaxPostings:        *maxPostings,
		AnonymizeCompanies: !*keepCompanies,
		Protected:          protected,
	})
	if err != nil {
		return fmt.Errorf("export dedup-replay: %w", err)
	}
	raw, err := json.MarshalIndent(arch, "", "  ")
	if err != nil {
		return fmt.Errorf("export dedup-replay: encode: %w", err)
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return fmt.Errorf("export dedup-replay: mkdir: %w", err)
	}
	if err := atomicfile.Write(*out, raw); err != nil {
		return fmt.Errorf("export dedup-replay: write %s: %w", *out, err)
	}

	totalEvents := 0
	for _, d := range arch.Days {
		totalEvents += len(d.Events)
	}
	if *asJSON {
		return e.reply(true, &dedupReplayExportReply{
			Path:     *out,
			Version:  arch.Version,
			Days:     len(arch.Days),
			Postings: len(arch.GroundTruth),
			Events:   totalEvents,
		}, nil, nil)
	}
	fmt.Fprintf(e.stdout, "exported sanitized replay archive (%d days, %d postings, %d events) to %s\n",
		len(arch.Days), len(arch.GroundTruth), totalEvents, *out)
	return nil
}

// readLedgerEventsReadOnly scans dir/events.jsonl without taking a lock,
// bounding each line to ledger.MaxLineBytes and tolerating a torn trailing line.
func readLedgerEventsReadOnly(path string) ([]ledger.Event, bool, error) {
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), ledger.MaxLineBytes)
	var (
		events []ledger.Event
		torn   bool
	)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ledger.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			// If more lines follow, this is mid-file corruption; if EOF, a torn tail.
			if sc.Scan() {
				return nil, false, fmt.Errorf("corrupt ledger event line: %w", err)
			}
			torn = true
			break
		}
		events = append(events, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	return events, torn, nil
}
