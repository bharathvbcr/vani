package main

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"path/filepath"
	"slices"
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

// TestNoLegacySortCalls rejects legacy sort.Strings, sort.Ints, sort.Float64s,
// sort.Slice, and sort.SliceStable calls across all production and test Go
// files in cmd/ and internal/. Non-slice sort helpers (sort.Search*,
// sort.StringsAreSorted, sort.Sort(sort.Reverse(...))) remain allowed.
func TestNoLegacySortCalls(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := 0
	var violations []string
	for _, sub := range []string{"cmd", "internal"} {
		dir := filepath.Join(root, sub)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			files++
			violations = append(violations, findLegacySortCallsInFile(fset, file)...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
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

func ok(xs []string, fs []float64) bool {
	_ = sort.Search(len(xs), func(i int) bool { return xs[i] >= "a" })
	_ = sort.SearchStrings(xs, "a")
	_ = sort.SearchFloat64s(fs, 1.0)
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

func TestFloatSortAndComparatorNaNOrdering(t *testing.T) {
	// slices.Sort places NaN first, matching sort.Float64s.
	xs := []float64{2.5, math.NaN(), -1.0, math.NaN(), 0.0}
	slices.Sort(xs)
	if !math.IsNaN(xs[0]) || !math.IsNaN(xs[1]) || xs[2] != -1.0 || xs[3] != 0.0 || xs[4] != 2.5 {
		t.Fatalf("slices.Sort with NaN produced unexpected order: %v", xs)
	}

	// Custom float64 comparator using cmp.Compare produces strict total order with NaN.
	type scored struct {
		id string
		v  float64
	}
	items := []scored{
		{id: "b", v: math.NaN()},
		{id: "c", v: 1.0},
		{id: "a", v: math.NaN()},
		{id: "d", v: 3.0},
		{id: "e", v: -2.0},
	}
	slices.SortFunc(items, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.v, a.v), cmp.Compare(a.id, b.id))
	})
	wantIDs := []string{"d", "c", "e", "a", "b"}
	for i, w := range wantIDs {
		if items[i].id != w {
			t.Fatalf("items[%d]=%+v, want id %q (full: %+v)", i, items[i], w, items)
		}
	}
}
