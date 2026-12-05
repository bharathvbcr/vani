package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/lca"
)

// lcaIndexPath is where the merged LCA index lives.
func lcaIndexPath(stateDir string) string { return filepath.Join(stateDir, "lca", "index.json") }

// lcaNotes is where loadLCA says that it had to refuse or could not write the
// lookup view. A routine rebuild (no view yet, or the index was re-imported)
// is silent.
var lcaNotes io.Writer = os.Stderr

// loadLCA opens the lookup view of the index (index.view beside index.json,
// bound to the index file's checksum), or returns nil when no index has been
// imported yet. A missing, stale or corrupt view is rebuilt from the full
// index, so the answers are the index's either way. Any other failure (a
// corrupt index) is an error, never a silent "no data".
func loadLCA(stateDir string) (lca.Looker, error) {
	path := lcaIndexPath(stateDir)
	v, info, err := lca.LoadView(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lca index: %w", err)
	}
	if !info.Routine() {
		fmt.Fprintf(lcaNotes, "vani: lca view %s was rebuilt from the index (reason: %v; write error: %v)\n", lca.ViewPath(path), info.Reason, info.WriteErr)
	}
	return v, nil
}

// loadLCAIndex opens the full index for a merge, or returns nil when none has
// been imported yet.
func loadLCAIndex(stateDir string) (*lca.Index, error) {
	x, err := lca.Load(lcaIndexPath(stateDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lca index: %w", err)
	}
	return x, nil
}

func (e *env) cmdLCA(args []string) error {
	if len(args) == 0 {
		return usagef("lca: expected import or lookup")
	}
	switch args[0] {
	case "import":
		return e.lcaImport(args[1:])
	case "lookup":
		return e.lcaLookup(args[1:])
	}
	return usagef("lca: unknown subcommand %q", args[0])
}

// importWaiting is the one line an import prints when another import of the
// same index still holds its lock after a couple of seconds.
func (e *env) importWaiting(index string) {
	fmt.Fprintf(e.stderr, "waiting for another import of %s to finish…\n", index)
}

func (e *env) lcaImport(args []string) error {
	fs := e.newFlags("lca import")
	asJSON := e.jsonFlag(fs, `{"file","employers","fiscal_years","replaced"} on stdout; replaced lists the earlier files this one replaced, and is omitted when none`)
	replace := fs.Bool("replace", false, "allow this file to replace earlier files for its fiscal year that hold more cases than it does (refused otherwise)")
	if err := parsePositional(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usagef("lca import: expected one CSV file (see docs/LCA.md)")
	}
	path := fs.Arg(0)
	f, err := atomicfile.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	part, err := lca.Import(f, filepath.Base(path))
	if err != nil {
		return fmt.Errorf("lca import %s: %w", path, err)
	}
	ctx, stop := signalContext()
	defer stop()
	x, replaced, err := lca.UpdateContext(ctx, lcaIndexPath(e.stateDir), part, lca.UpdateOptions{Replace: *replace, Waiting: e.importWaiting})
	if err != nil {
		if errors.Is(err, lca.ErrShrinks) {
			return fmt.Errorf("lca import %s: %w (nothing changed; pass --replace to replace it anyway)", path, err)
		}
		return fmt.Errorf("lca index: %w", err)
	}
	var replacedNames []string
	for _, s := range replaced {
		replacedNames = append(replacedNames, s.Name)
	}
	return e.reply(*asJSON, struct {
		File        string `json:"file"`
		Employers   int    `json:"employers"`
		FiscalYears []int  `json:"fiscal_years"`
		// Replaced names the earlier files this one replaced: same fiscal year.
		Replaced []string `json:"replaced,omitempty"`
	}{filepath.Base(path), x.Employers(), nonNil(x.Coverage()), replacedNames}, nil, func() {
		fmt.Fprintf(e.stdout, "imported %s: %d employers, fiscal years %v\n", filepath.Base(path), x.Employers(), x.Coverage())
		if len(replacedNames) > 0 {
			fmt.Fprintf(e.stdout, "replaced the earlier file(s) for the same fiscal year: %s\n", strings.Join(replacedNames, ", "))
		}
	})
}

// lcaLookupReply is `vani lca lookup --json`: the badge's parts and its text.
// Certified is keyed by fiscal year.
type lcaLookupReply struct {
	Company     string      `json:"company"`
	MatchedName string      `json:"matched_name"`
	Confidence  string      `json:"confidence"`
	Certified   map[int]int `json:"certified"`
	Total       int         `json:"total"`
	FiscalYears []int       `json:"fiscal_years"`
	Badge       string      `json:"badge"`
}

func (e *env) lcaLookup(args []string) error {
	fs := e.newFlags("lca lookup")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parsePositional(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usagef("lca lookup: expected a company name")
	}
	x, err := loadLCA(e.stateDir)
	if err == nil && x == nil {
		err = errors.New("no LCA data imported yet (vani lca import <file.csv>)")
	}
	if err != nil {
		return err
	}
	company := strings.Join(fs.Args(), " ")
	b := x.Lookup(company)
	out := lcaLookupReply{Company: company, MatchedName: b.MatchedName, Confidence: b.Confidence,
		Certified: b.Certified, Total: b.Total, FiscalYears: nonNil(b.FYs), Badge: b.String()}
	if out.Certified == nil {
		out.Certified = map[int]int{}
	}
	return e.reply(*asJSON, out, nil, func() { fmt.Fprintln(e.stdout, b.String()) })
}

// lcaBadger adapts the LCA index to pipeline.Badger.
type lcaBadger struct{ x lca.Looker }

func (b lcaBadger) Badge(company string) string { return b.x.Lookup(company).String() }
