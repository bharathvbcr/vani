package decide

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

var bannedLegacySortFuncs = map[string]bool{
	"Strings":     true,
	"Ints":        true,
	"Float64s":    true,
	"Slice":       true,
	"SliceStable": true,
}

func findLegacySortCallsInFile(fset *token.FileSet, f *ast.File) []string {
	sortNames := map[string]bool{}
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil || ip != "sort" {
			continue
		}
		if imp.Name == nil {
			sortNames["sort"] = true
		} else if imp.Name.Name != "_" && imp.Name.Name != "." {
			sortNames[imp.Name.Name] = true
		}
	}
	if len(sortNames) == 0 {
		return nil
	}
	var violations []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !bannedLegacySortFuncs[sel.Sel.Name] {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if ok && sortNames[id.Name] {
			pos := fset.Position(call.Pos())
			violations = append(violations, pos.String()+": sort."+sel.Sel.Name)
		}
		return true
	})
	return violations
}

func TestNoLegacySortCalls(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	root := filepath.Dir(file)
	fset := token.NewFileSet()
	files := 0
	var violations []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		violations = append(violations, findLegacySortCallsInFile(fset, f)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("scanned no Go files: the check did not run")
	}
	if len(violations) > 0 {
		t.Fatalf("legacy sort calls are forbidden (use slices.Sort / slices.SortFunc / slices.SortStableFunc):\n%s",
			strings.Join(violations, "\n"))
	}
}

func TestNoLegacySortCallsDetectsSyntheticViolations(t *testing.T) {
	const badSrc = `package synthetic

import (
	"sort"
	s "sort"
)

func bad(xs []string, ys []int, zs []float64) {
	sort.Strings(xs)
	sort.Ints(ys)
	sort.Float64s(zs)
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	s.SliceStable(xs, func(i, j int) bool { return xs[i] < xs[j] })
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "synthetic_bad.go", badSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := findLegacySortCallsInFile(fset, f)
	if len(got) != 5 {
		t.Fatalf("expected 5 violations in synthetic bad source, got %d: %v", len(got), got)
	}

	const goodSrc = `package synthetic

import "sort"

func ok(xs []string) bool {
	_ = sort.SearchStrings(xs, "a")
	return sort.StringsAreSorted(xs)
}
`
	f2, err := parser.ParseFile(fset, "synthetic_good.go", goodSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got2 := findLegacySortCallsInFile(fset, f2); len(got2) != 0 {
		t.Fatalf("expected 0 violations in allowed sort source, got %v", got2)
	}
}
