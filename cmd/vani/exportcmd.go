package main

import (
	"fmt"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// heldoutExportPath is where the owner-labelled keys and text hashes go by
// default: under Vani's state dir, never inside another repository.
func (e *env) heldoutExportPath() string {
	return filepath.Join(e.stateDir, "export", "heldout", "owner_labels.jsonl")
}

// signaturesExportPath is where the owner-labelled posting door fingerprints go
// by default: beside owner_labels.jsonl under Vani's state dir.
func (e *env) signaturesExportPath() string {
	return filepath.Join(e.stateDir, "export", "heldout", "signatures.json")
}

// cmdExport is `vani export heldout` or `vani export posting-fingerprints`.
func (e *env) cmdExport(args []string) error {
	const want = "export: want `export heldout`, `export posting-fingerprints` or `export pooled-vectors`"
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
	asJSON := e.jsonFlag(fs, `{"path","exported","missing","skipped"} on stdout`)
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = e.signaturesExportPath()
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	snap := ledger.Snapshot{Records: recs}
	n, missing, skipped, err := eval.ExportLabelledFingerprintsLocked(path, s, func(k posting.Key) (string, bool) {
		r, ok := findRecord(snap, k)
		return r.Posting.Description, ok
	}, *seed)
	if err != nil {
		return err
	}
	var skippedKeys []posting.Key
	for _, sk := range skipped {
		skippedKeys = append(skippedKeys, posting.Key(sk.Key))
	}
	var missingErr error
	if len(missing) > 0 {
		missingErr = fmt.Errorf("export posting-fingerprints: %d labelled posting(s) have no text and are not in the export", len(missing))
	}
	if *asJSON {
		return e.reply(true, &heldoutReply{Path: path, Exported: n, Missing: nonNil(missing), Skipped: skippedKeys}, missingErr, nil)
	}
	fmt.Fprintf(e.stdout, "exported %d posting fingerprint(s) to %s\n", n, path)
	for _, k := range missing {
		fmt.Fprintf(e.stderr, "vani: no text for labelled posting %s; left out of the export\n", k)
	}
	for _, sk := range skipped {
		fmt.Fprintf(e.stderr, "vani: skipped labelled posting %s (%s); left out of the fingerprint export\n", sk.Key, sk.Reason)
	}
	return missingErr
}

// heldoutReply is `vani export heldout --json` and `vani export posting-fingerprints --json`.
// Missing are the labelled keys with no text, left out of the export; any makes
// the reply a failure. Skipped are labelled keys that could not be signed
// (fewer than 8 words, over 1 MiB, or unassigned Unicode code points).
type heldoutReply struct {
	Path     string        `json:"path"`
	Exported int           `json:"exported"`
	Missing  []posting.Key `json:"missing"`
	Skipped  []posting.Key `json:"skipped,omitempty"`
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

func (e *env) warnf(format string, args ...any) {
	e.stderrMu.Lock()
	defer e.stderrMu.Unlock()
	fmt.Fprintf(e.stderr, format, args...)
}

// reexportHeldout is the label store's AfterWrite hook: the held-out export and
// posting fingerprints follow every newly written label. A failure is reported,
// never fatal, because the label itself has been saved; `vani export heldout`
// and `vani export posting-fingerprints` repeat them.
func (e *env) reexportHeldout(s *eval.Store) {
	defer func() {
		if r := recover(); r != nil {
			// Never print r: a panic value may carry posting text.
			e.warnf("vani: held-out export panicked and was not updated; the label was saved\n")
		}
	}()
	recs, err := e.ledgerRecords()
	if err != nil {
		e.warnf("vani: held-out export not updated: %v\n", err)
		return
	}
	snap := ledger.Snapshot{Records: recs}
	lookup := func(k posting.Key) (string, bool) {
		r, ok := findRecord(snap, k)
		return r.Posting.Description, ok
	}
	x, err := eval.ExportHeldoutLocked(e.heldoutExportPath(), s, lookup)
	if err != nil {
		e.warnf("vani: held-out export not updated: %v\n", err)
		return
	}
	for _, k := range x.Missing {
		e.warnf("vani: no text for labelled posting %s; left out of the held-out export\n", k)
	}
	_, _, skipped, err := eval.ExportLabelledFingerprintsLocked(e.signaturesExportPath(), s, lookup, eval.DoorSeed)
	if err != nil {
		e.warnf("vani: posting fingerprints not updated: %v\n", err)
		return
	}
	for _, sk := range skipped {
		e.warnf("vani: skipped labelled posting %s (%s); left out of the fingerprint export\n", sk.Key, sk.Reason)
	}
}
