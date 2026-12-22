package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// heldoutExportPath is where the owner-labelled keys and text hashes go by
// default: under Vani's state dir, never inside another repository.
func (e *env) heldoutExportPath() string {
	return filepath.Join(e.stateDir, "export", "heldout", "owner_labels.jsonl")
}

// heldoutFingerprintsPath is where the posting-door MinHash signatures go by
// default: beside owner_labels.jsonl under Vani's state dir.
func (e *env) heldoutFingerprintsPath() string {
	return filepath.Join(e.stateDir, "export", "heldout", "signatures.json")
}

// retriageExportPath is where the materialized manual-retriage export goes by
// default: under Vani's state dir, never overwriting the live store.
func (e *env) retriageExportPath() string {
	return filepath.Join(e.stateDir, "export", "retriage", "readings.jsonl")
}

// cmdExport is `vani export heldout`, `vani export posting-fingerprints`,
// `vani export pooled-vectors`, or `vani export retriage`.
func (e *env) cmdExport(args []string) error {
	const want = "export: want `export heldout`, `export posting-fingerprints`, `export pooled-vectors` or `export retriage`"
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
	case "retriage":
		return e.cmdExportRetriage(args)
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
		path = e.heldoutFingerprintsPath()
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	snap := ledger.Snapshot{Records: recs}
	raw, missing, skipped, err := eval.ExportLabelledFingerprintsLocked(path, s, func(k posting.Key) (string, bool) {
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
	var missingErr error
	if len(missing) > 0 {
		missingErr = fmt.Errorf("export posting-fingerprints: %d labelled posting(s) have no text and are not in the export", len(missing))
	}
	if *asJSON {
		return e.reply(true, &heldoutReply{Path: path, Exported: len(doc.Entries), Missing: nonNil(missing), Skipped: skipped}, missingErr, nil)
	}
	fmt.Fprintf(e.stdout, "exported %d posting fingerprint(s) to %s\n", len(doc.Entries), path)
	for _, k := range skipped {
		fmt.Fprintf(e.stderr, "vani: held-out posting %s has fewer than %d words; skipped from fingerprints\n", k, eval.DoorNgramN)
	}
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
	Skipped  []string      `json:"skipped,omitempty"`
	failure
}

// retriageExportReply is `vani export retriage --json`.
type retriageExportReply struct {
	Path           string `json:"path"`
	SchemaVersion  string `json:"schema_version"`
	Exported       int    `json:"exported"`
	SkippedUnbound int    `json:"skipped_unbound"`
	failure
}

// cmdExportRetriage is `vani export retriage [--json] [--out PATH]`. It folds
// the manual retriage store via manualtriage.Read (removing all cleared keys)
// and writes only live bound readings in the versioned teacher-compatible
// `vani-retriage-export.v1` JSONL format.
func (e *env) cmdExportRetriage(args []string) error {
	if len(args) == 0 || args[0] != "retriage" {
		return usagef("export: want `export retriage [--out PATH]`")
	}
	fs := e.newFlags("export retriage")
	out := fs.String("out", "", "output file (default: <state dir>/export/retriage/readings.jsonl)")
	asJSON := e.jsonFlag(fs, `{"path","schema_version","exported","skipped_unbound"} on stdout`)
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = e.retriageExportPath()
	}
	res, err := manualtriage.Export(manualtriage.Dir(e.stateDir))
	if err != nil {
		return e.reply(*asJSON, nil, err, nil)
	}
	if err := manualtriage.WriteExport(path, res.Data); err != nil {
		return e.reply(*asJSON, nil, err, nil)
	}
	if *asJSON {
		return e.reply(true, &retriageExportReply{
			Path:           path,
			SchemaVersion:  manualtriage.ExportSchemaVersion,
			Exported:       res.Rows,
			SkippedUnbound: res.SkippedUnbound,
		}, nil, nil)
	}
	if res.SkippedUnbound > 0 {
		fmt.Fprintf(e.stdout, "exported %d bound retriage reading(s) (%d unbound skipped) to %s\n", res.Rows, res.SkippedUnbound, path)
	} else {
		fmt.Fprintf(e.stdout, "exported %d bound retriage reading(s) to %s\n", res.Rows, path)
	}
	return nil
}

// exportHeldout writes the held-out export for s to path (atomically) and
// returns the posting count and the labelled keys that had no usable text.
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
	return x.Postings, x.Missing, nil
}

// reexportHeldout is the label store's AfterWrite hook: both owner_labels.jsonl
// and signatures.json follow every newly written label. A failure is reported,
// never fatal, because the label itself has been saved; `vani export heldout`
// and `vani export posting-fingerprints` repeat them.
func (e *env) reexportHeldout(s *eval.Store) {
	defer func() {
		if r := recover(); r != nil {
			// Never print r: a panic value may carry posting text.
			fmt.Fprintln(e.stderr, "vani: held-out export panicked and was not updated; the label was saved")
		}
	}()
	recs, err := e.ledgerRecords()
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: held-out export not updated: %v\n", err)
		return
	}
	snap := ledger.Snapshot{Records: recs}
	ledgerText := func(k posting.Key) (string, bool) {
		r, ok := findRecord(snap, k)
		return r.Posting.Description, ok
	}
	x, err := eval.ExportHeldoutLocked(e.heldoutExportPath(), s, ledgerText)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: held-out export not updated: %v\n", err)
	} else {
		for _, k := range x.Missing {
			fmt.Fprintf(e.stderr, "vani: no text for labelled posting %s; left out of the held-out export\n", k)
		}
	}
	_, _, skipped, err := eval.ExportLabelledFingerprintsLocked(e.heldoutFingerprintsPath(), s, ledgerText, eval.DoorSeed)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: posting fingerprints not updated: %v\n", err)
		return
	}
	for _, k := range skipped {
		fmt.Fprintf(e.stderr, "vani: held-out posting %s has fewer than %d words; skipped from fingerprints\n", k, eval.DoorNgramN)
	}
}
