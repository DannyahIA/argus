package graph

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/DannyahIA/argus/internal/review"
)

// Synthetic graphs are built only from the exported Nodes/Edges
// slices, with no builder index: the rules must not depend on it.

func pkgNode(path, name string) Node {
	return Node{ID: "pkg:" + path + "|" + name, Kind: KindPackage, Name: name, Package: path}
}

func fileNode(rel, pkg string) Node {
	name := rel
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		name = rel[i+1:]
	}
	return Node{ID: "file:" + rel, Kind: KindFile, Name: name, Package: pkg, File: rel,
		Test: strings.HasSuffix(rel, "_test.go")}
}

func symNode(pkg, name, kind, file string, line int, exported bool) Node {
	return Node{ID: "sym:" + pkg + "." + name, Kind: kind, Name: name, Package: pkg,
		File: file, Line: line, Exported: exported, Test: strings.HasSuffix(file, "_test.go")}
}

func edge(from, to, kind string) Edge {
	return Edge{From: from, To: to, Kind: kind, Count: 1}
}

func byCategory(findings []review.Finding, category string) []review.Finding {
	var out []review.Finding
	for _, f := range findings {
		if f.Category == category {
			out = append(out, f)
		}
	}
	return out
}

func TestFindingsImportCycle(t *testing.T) {
	g := &Graph{
		Nodes: []Node{
			pkgNode("example.com/a", "a"),
			pkgNode("example.com/b", "b"),
			pkgNode("example.com/c", "c"),
			pkgNode("example.com/a", "a_test"), // external test package
			fileNode("a/a.go", "example.com/a"),
			fileNode("b/b.go", "example.com/b"),
			fileNode("a/a_test.go", "example.com/a"),
		},
		Edges: []Edge{
			edge("pkg:example.com/a|a", "pkg:example.com/b|b", EdgeImports),
			edge("pkg:example.com/b|b", "pkg:example.com/a|a", EdgeImports),
			edge("file:a/a.go", "pkg:example.com/b|b", EdgeImports),
			edge("file:b/b.go", "pkg:example.com/a|a", EdgeImports),
			// foo_test importing foo is not a cycle; c is acyclic.
			edge("file:a/a_test.go", "pkg:example.com/a|a", EdgeImports),
			edge("pkg:example.com/c|c", "pkg:example.com/a|a", EdgeImports),
		},
	}
	cycles := byCategory(g.Findings(), "import-cycle")
	if len(cycles) != 1 {
		t.Fatalf("expected 1 import-cycle finding, got %+v", g.Findings())
	}
	f := cycles[0]
	if f.Severity != review.SeverityWarning || f.Source != "static" {
		t.Errorf("unexpected severity/source: %+v", f)
	}
	if f.File != "a/a.go" {
		t.Errorf("cycle location = %q, want the importing file a/a.go", f.File)
	}
	for _, want := range []string{"2 local packages", "example.com/a -> example.com/b -> example.com/a"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("cycle message missing evidence %q: %s", want, f.Message)
		}
	}
	if f.Suggestion == "" {
		t.Error("cycle finding should carry a suggestion")
	}
}

func TestFindingsNoCycleWhenAcyclicOrExternalTestOnly(t *testing.T) {
	g := &Graph{
		Nodes: []Node{
			pkgNode("example.com/foo", "foo"),
			pkgNode("example.com/helper", "helper"),
			pkgNode("example.com/foo", "foo_test"),
			fileNode("foo/foo.go", "example.com/foo"),
			fileNode("foo/foo_test.go", "example.com/foo"),
			fileNode("helper/h.go", "example.com/helper"),
		},
		Edges: []Edge{
			edge("pkg:example.com/helper|helper", "pkg:example.com/foo|foo", EdgeImports),
			edge("file:helper/h.go", "pkg:example.com/foo|foo", EdgeImports),
			// The idiomatic external-test pattern, through a helper.
			edge("file:foo/foo_test.go", "pkg:example.com/helper|helper", EdgeImports),
			edge("pkg:example.com/foo|foo_test", "pkg:example.com/helper|helper", EdgeImports),
		},
	}
	if cycles := byCategory(g.Findings(), "import-cycle"); len(cycles) != 0 {
		t.Fatalf("external test pattern reported as cycle: %+v", cycles)
	}
}

func TestFindingsSelfImportCycle(t *testing.T) {
	g := &Graph{
		Nodes: []Node{
			pkgNode("example.com/a", "a"),
			fileNode("a/a.go", "example.com/a"),
		},
		Edges: []Edge{
			edge("pkg:example.com/a|a", "pkg:example.com/a|a", EdgeImports),
			edge("file:a/a.go", "pkg:example.com/a|a", EdgeImports),
		},
	}
	cycles := byCategory(g.Findings(), "import-cycle")
	if len(cycles) != 1 || !strings.Contains(cycles[0].Message, "imports itself") {
		t.Fatalf("expected self-import cycle, got %+v", cycles)
	}
}

// couplingGraph builds one hub package importing n local leaf
// packages, plus the leaves themselves.
func couplingGraph(n int) *Graph {
	g := &Graph{}
	g.Nodes = append(g.Nodes, pkgNode("example.com/hub", "hub"), fileNode("hub/hub.go", "example.com/hub"))
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("example.com/leaf%d", i)
		g.Nodes = append(g.Nodes, pkgNode(p, fmt.Sprintf("leaf%d", i)))
		g.Edges = append(g.Edges,
			edge("pkg:example.com/hub|hub", "pkg:"+p+"|"+fmt.Sprintf("leaf%d", i), EdgeImports),
			edge("file:hub/hub.go", "pkg:"+p+"|"+fmt.Sprintf("leaf%d", i), EdgeImports),
		)
	}
	return g
}

func TestFindingsHighCouplingOutlier(t *testing.T) {
	g := couplingGraph(highCouplingMinFanOut + 1) // 9 local imports, median 0
	found := byCategory(g.Findings(), "high-coupling")
	if len(found) != 1 {
		t.Fatalf("expected 1 high-coupling finding, got %+v", g.Findings())
	}
	f := found[0]
	if f.Severity != review.SeverityWarning || f.File != "hub/hub.go" || f.Source != "static" {
		t.Errorf("unexpected finding: %+v", f)
	}
	for _, want := range []string{"imports 9 distinct local packages", "median 0", "example.com/leaf0"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("message missing evidence %q: %s", want, f.Message)
		}
	}
}

func TestFindingsHighCouplingBelowFloorAndUniform(t *testing.T) {
	// Below the absolute floor: ordinary composition, never flagged.
	if found := byCategory(couplingGraph(highCouplingMinFanOut-1).Findings(), "high-coupling"); len(found) != 0 {
		t.Fatalf("fan-out below floor flagged: %+v", found)
	}

	// Uniformly dense: every package imports 8 others, so the
	// median is 8 and nobody is a 3x outlier.
	g := &Graph{}
	const n = 9
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("example.com/p%d", i)
		g.Nodes = append(g.Nodes, pkgNode(p, fmt.Sprintf("p%d", i)))
	}
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if i != j {
				g.Edges = append(g.Edges, edge(
					fmt.Sprintf("pkg:example.com/p%d|p%d", i, i),
					fmt.Sprintf("pkg:example.com/p%d|p%d", j, j), EdgeImports))
			}
		}
	}
	if found := byCategory(g.Findings(), "high-coupling"); len(found) != 0 {
		t.Fatalf("uniformly dense graph flagged as coupling outliers: %+v", found)
	}
}

func TestFindingsHubFileOutlier(t *testing.T) {
	g := &Graph{}
	// hub.go defines one symbol called (weighted) 5 times from each
	// of 6 other files: degree 30 versus a median file degree of 5.
	g.Nodes = append(g.Nodes,
		fileNode("hub.go", "example.com/app"),
		symNode("example.com/app", "hub", KindFunction, "hub.go", 3, false),
	)
	g.Edges = append(g.Edges, edge("file:hub.go", "sym:example.com/app.hub", EdgeDefines))
	for i := 0; i < 6; i++ {
		rel := fmt.Sprintf("caller%d.go", i)
		name := fmt.Sprintf("caller%d", i)
		g.Nodes = append(g.Nodes,
			fileNode(rel, "example.com/app"),
			symNode("example.com/app", name, KindFunction, rel, 3, false),
		)
		g.Edges = append(g.Edges,
			edge("file:"+rel, "sym:example.com/app."+name, EdgeDefines),
			Edge{From: "sym:example.com/app." + name, To: "sym:example.com/app.hub", Kind: EdgeCalls, Count: 5},
		)
	}
	found := byCategory(g.Findings(), "hub-file")
	if len(found) != 1 {
		t.Fatalf("expected 1 hub-file finding, got %+v", g.Findings())
	}
	f := found[0]
	if f.Severity != review.SeverityInfo || f.File != "hub.go" || f.Source != "static" {
		t.Errorf("unexpected finding: %+v", f)
	}
	for _, want := range []string{"weighted degree 30", "median 5", "7 non-test files"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("message missing evidence %q: %s", want, f.Message)
		}
	}
}

func TestFindingsHubFileNeedsPopulationAndOutlier(t *testing.T) {
	// Same shape as the outlier test but too few files for a median.
	g := &Graph{Nodes: []Node{
		fileNode("hub.go", "example.com/app"),
		symNode("example.com/app", "hub", KindFunction, "hub.go", 3, false),
		fileNode("a.go", "example.com/app"),
		symNode("example.com/app", "a", KindFunction, "a.go", 3, false),
	}, Edges: []Edge{
		edge("file:hub.go", "sym:example.com/app.hub", EdgeDefines),
		edge("file:a.go", "sym:example.com/app.a", EdgeDefines),
		{From: "sym:example.com/app.a", To: "sym:example.com/app.hub", Kind: EdgeCalls, Count: 50},
	}}
	if found := byCategory(g.Findings(), "hub-file"); len(found) != 0 {
		t.Fatalf("hub flagged without a file population: %+v", found)
	}
}

func TestFindingsUnusedExportOnlyWhereConfident(t *testing.T) {
	internal := "example.com/app/internal/store"
	library := "example.com/app/store"
	mainPkg := "example.com/app"
	g := &Graph{
		Nodes: []Node{
			pkgNode(internal, "store"),
			pkgNode(library, "store"),
			pkgNode(mainPkg, "main"),
			// Flagged: internal, exported, no incoming edges.
			symNode(internal, "Unused", KindFunction, "internal/store/store.go", 10, true),
			// Not flagged: internal but called.
			symNode(internal, "Used", KindFunction, "internal/store/store.go", 20, true),
			symNode(internal, "caller", KindFunction, "internal/store/store.go", 30, false),
			// Not flagged: a method (interface dispatch is implicit).
			symNode(internal, "Thing.Do", KindMethod, "internal/store/store.go", 40, true),
			// Flagged: a type referenced only by its own method.
			symNode(internal, "Thing", KindType, "internal/store/store.go", 35, true),
			// Flagged: recursion alone is not use.
			symNode(internal, "Recursive", KindFunction, "internal/store/store.go", 50, true),
			// Not flagged: ordinary library package — public API.
			symNode(library, "PublicAPI", KindFunction, "store/store.go", 10, true),
			// Flagged: main packages cannot be imported.
			symNode(mainPkg, "Helper", KindFunction, "main.go", 12, true),
			symNode(mainPkg, "main", KindFunction, "main.go", 5, false),
			// Not flagged: unexported, and test entry points.
			symNode(internal, "helper", KindFunction, "internal/store/store.go", 60, false),
			symNode(internal, "TestThing", KindFunction, "internal/store/store.go", 70, true),
		},
		Edges: []Edge{
			edge("sym:"+internal+".caller", "sym:"+internal+".Used", EdgeCalls),
			edge("sym:"+internal+".Thing.Do", "sym:"+internal+".Thing", EdgeReferences),
			edge("sym:"+internal+".Recursive", "sym:"+internal+".Recursive", EdgeCalls),
		},
	}
	found := byCategory(g.Findings(), "unused-export")
	var names []string
	for _, f := range found {
		if f.Severity != review.SeverityInfo || f.Source != "static" {
			t.Errorf("unexpected severity/source: %+v", f)
		}
		if !strings.Contains(f.Message, "0 incoming") || !strings.Contains(f.Message, "heuristic") {
			t.Errorf("message must carry numeric evidence and declare the heuristic: %s", f.Message)
		}
		names = append(names, f.Message)
	}
	joined := strings.Join(names, "\n")
	for _, want := range []string{"Unused", "Thing", "Recursive", "Helper"} {
		if !strings.Contains(joined, " "+want+" ") {
			t.Errorf("expected unused-export for %s, got:\n%s", want, joined)
		}
	}
	for _, unwanted := range []string{"Used", "PublicAPI", "TestThing", "helper"} {
		if strings.Contains(joined, " "+unwanted+" ") {
			t.Errorf("unexpected unused-export for %s:\n%s", unwanted, joined)
		}
	}
	if len(found) != 4 {
		t.Fatalf("expected 4 unused-export findings, got %d:\n%s", len(found), joined)
	}
	// Location comes from the symbol node.
	for _, f := range found {
		if strings.Contains(f.Message, " Unused ") && (f.File != "internal/store/store.go" || f.Line != 10) {
			t.Errorf("Unused location = %s:%d, want internal/store/store.go:10", f.File, f.Line)
		}
	}
}

func TestFindingsUnusedExportSuppressedByParseErrors(t *testing.T) {
	internal := "example.com/app/internal/store"
	g := &Graph{
		ParseErrors: 1,
		Nodes: []Node{
			pkgNode(internal, "store"),
			symNode(internal, "Unused", KindFunction, "internal/store/store.go", 10, true),
		},
	}
	if found := byCategory(g.Findings(), "unused-export"); len(found) != 0 {
		t.Fatalf("unused-export must be suppressed when files failed to parse: %+v", found)
	}
}

func TestFindingsDeterministicRegardlessOfOrder(t *testing.T) {
	g := couplingGraph(highCouplingMinFanOut + 2)
	// Add a cycle and an unused export so several rules fire.
	internal := "example.com/app/internal/x"
	g.Nodes = append(g.Nodes,
		pkgNode("example.com/a", "a"), pkgNode("example.com/b", "b"),
		fileNode("a/a.go", "example.com/a"), fileNode("b/b.go", "example.com/b"),
		pkgNode(internal, "x"),
		symNode(internal, "Unused", KindFunction, "internal/x/x.go", 7, true),
	)
	g.Edges = append(g.Edges,
		edge("pkg:example.com/a|a", "pkg:example.com/b|b", EdgeImports),
		edge("pkg:example.com/b|b", "pkg:example.com/a|a", EdgeImports),
		edge("file:a/a.go", "pkg:example.com/b|b", EdgeImports),
	)
	first := g.Findings()
	if len(first) < 3 {
		t.Fatalf("expected findings from several rules, got %+v", first)
	}
	// Reverse nodes and edges: the output must not change.
	rev := &Graph{}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		rev.Nodes = append(rev.Nodes, g.Nodes[i])
	}
	for i := len(g.Edges) - 1; i >= 0; i-- {
		rev.Edges = append(rev.Edges, g.Edges[i])
	}
	if second := rev.Findings(); !reflect.DeepEqual(first, second) {
		t.Fatalf("findings not deterministic under reordering:\nfirst:  %+v\nsecond: %+v", first, second)
	}
	// Warnings sort before info.
	for i := 1; i < len(first); i++ {
		if first[i].Severity > first[i-1].Severity {
			t.Fatalf("findings not ordered by severity: %+v", first)
		}
	}
}

func TestFindingsEmptyAndNilGraph(t *testing.T) {
	if got := (&Graph{}).Findings(); len(got) != 0 {
		t.Fatalf("empty graph produced findings: %+v", got)
	}
	var nilGraph *Graph
	if got := nilGraph.Findings(); len(got) != 0 {
		t.Fatalf("nil graph produced findings: %+v", got)
	}
}
