package graph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCentralityRanksHubs(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	hubs := g.Centrality()
	if len(hubs) == 0 {
		t.Fatal("expected hubs")
	}
	for i := 1; i < len(hubs); i++ {
		if hubs[i].Degree > hubs[i-1].Degree {
			t.Fatalf("hubs not sorted by degree: %+v", hubs)
		}
	}
	// Store.Get is called by run and calls Describe: a real hub.
	var get *Hub
	for i := range hubs {
		if hubs[i].Node.Name == "Store.Get" {
			get = &hubs[i]
		}
	}
	if get == nil || get.In == 0 || get.Out == 0 {
		t.Errorf("Store.Get should have both in and out edges: %+v", get)
	}
	if pkgs := g.PackageCentrality(); len(pkgs) == 0 {
		t.Error("expected package hubs")
	}
	text := RenderText(g, g.Select(nil, DefaultBudget()))
	for _, want := range []string{"Hub symbols (centrality):", "Hub packages (centrality):"} {
		if !strings.Contains(text, want) {
			t.Errorf("text render missing %q", want)
		}
	}
	js, err := RenderJSON(g, g.Select(nil, DefaultBudget()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `"hubs"`) || !strings.Contains(js, `"package_hubs"`) {
		t.Errorf("JSON render missing hubs:\n%s", js)
	}
}

func TestImpactDirectTransitiveAndDependencies(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	imp, _, err := g.ImpactOf("Item.Describe", 3)
	if err != nil {
		t.Fatal(err)
	}
	// Store.Get calls Describe directly; run calls Get, main calls run.
	var direct []string
	for _, n := range imp.Direct {
		direct = append(direct, n.Name)
	}
	if len(direct) != 1 || direct[0] != "Store.Get" {
		t.Errorf("direct dependents = %v, want [Store.Get]", direct)
	}
	depths := map[string]int{}
	for _, tn := range imp.Transitive {
		depths[tn.Node.Name] = tn.Depth
	}
	if depths["run"] != 2 || depths["main"] != 3 {
		t.Errorf("transitive depths = %v, want run=2 main=3", depths)
	}

	imp, _, err = g.ImpactOf("store.New", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(imp.Direct) != 1 || imp.Direct[0].Name != "main" {
		t.Errorf("store.New direct dependents = %+v, want main", imp.Direct)
	}
	if len(imp.Transitive) != 0 {
		t.Errorf("depth 1 should have no transitive dependents, got %+v", imp.Transitive)
	}
}

func TestImpactNotFoundSuggestsNearMatches(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	_, suggestions, err := g.ImpactOf("Describ", 3)
	if err == nil {
		t.Fatal("expected not-found error")
	}
	found := false
	for _, s := range suggestions {
		if s.Name == "Item.Describe" {
			found = true
		}
	}
	if !found {
		t.Errorf("suggestions should include Item.Describe, got %+v", suggestions)
	}
}

func TestImportCyclesDetected(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/cyc\n\ngo 1.23\n",
		"a/a.go": "package a\n\nimport \"example.com/cyc/b\"\n\nvar _ = b.B\n",
		"b/b.go": "package b\n\nimport \"example.com/cyc/a\"\n\nvar B = 1\n\nvar _ = a.A\n",
		"c/c.go": "package c\n\nvar C = 1\n",
	}
	// a.A must exist for realism; the graph does not type-check.
	files["a/a.go"] += "\nvar A = 1\n"
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	cycles := g.ImportCycles()
	if len(cycles) != 1 || len(cycles[0]) != 2 {
		t.Fatalf("expected one 2-package cycle, got %v", cycles)
	}
	if text := RenderText(g, g.Select(nil, DefaultBudget())); !strings.Contains(text, "Import cycles:") {
		t.Errorf("text render missing import cycles:\n%s", text)
	}
}

func TestSelectReportsCutFiles(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	// One file max: everything else relevant must be reported cut.
	sel := g.Select(map[string]int{"main.go": 2}, Budget{MaxTokens: 3000, MaxFiles: 1, MaxCharsPerFile: 3000})
	if len(sel.Files) != 1 {
		t.Fatalf("expected 1 selected file, got %+v", sel.Files)
	}
	if len(sel.Cut) == 0 {
		t.Fatal("expected cut files to be reported")
	}
	for _, c := range sel.Cut {
		if c.Path == sel.Files[0].Path {
			t.Errorf("selected file %s also listed as cut", c.Path)
		}
		if c.Reason != "file limit reached" {
			t.Errorf("cut reason = %q, want file limit reached", c.Reason)
		}
		if c.Score <= 0 {
			t.Errorf("cut file %s should carry its rank score", c.Path)
		}
	}
	// Ranked: scores non-increasing.
	for i := 1; i < len(sel.Cut); i++ {
		if sel.Cut[i].Score > sel.Cut[i-1].Score {
			t.Errorf("cut list not ranked: %+v", sel.Cut)
		}
	}
	text := RenderText(g, sel)
	if !strings.Contains(text, "Cut by budget") {
		t.Errorf("text render missing cut section:\n%s", text)
	}
	if summary := g.ContextSummary(sel); !strings.Contains(summary, "cut by the context budget") {
		t.Errorf("context summary should warn the model about the cut:\n%s", summary)
	}
}

// B3: package foo_test importing foo is the idiomatic external test
// pattern, not an import cycle.
func TestExternalTestPackageIsNotImportCycle(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":      "module example.com/y\n\ngo 1.23\n",
		"a/a.go":      "package a\n\nvar A = 1\n",
		"a/a_test.go": "package a_test\n\nimport \"example.com/y/a\"\n\nvar _ = a.A\n",
		"b/b.go":      "package b\n\nimport \"example.com/y/a\"\n\nvar _ = a.A\n",
		"b/b_test.go": "package b_test\n\nimport \"example.com/y/b\"\n\nvar _ = b.B\n",
	}
	files["b/b.go"] += "\nvar B = 1\n"
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	if cycles := g.ImportCycles(); len(cycles) != 0 {
		t.Fatalf("external test packages reported as cycles: %v", cycles)
	}
}

// B2: a symlinked Go file must not enter the graph.
func TestBuildSkipsSymlinkedFiles(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "evil.go")
	if err := os.WriteFile(target, []byte("package evil\n\nvar Secret = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	files := map[string]string{
		"go.mod":  "module example.com/z\n\ngo 1.23\n",
		"main.go": "package main\n\nfunc main() {}\n",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(root, "link.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	g, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range g.Nodes {
		if n.File == "link.go" || n.Name == "Secret" || n.Name == "evil" {
			t.Fatalf("symlinked file entered the graph: %+v", n)
		}
	}
}

func TestExternalTestThroughHelperIsNotCycle(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":          "module example.com/p\n\ngo 1.23\n",
		"foo/foo.go":      "package foo\n\nfunc F() {}\n",
		"helper/h.go":     "package helper\n\nimport \"example.com/p/foo\"\n\nfunc H() { foo.F() }\n",
		"foo/foo_test.go": "package foo_test\n\nimport \"example.com/p/helper\"\n\nfunc use() { helper.H() }\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g, err := Build(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cycles := g.ImportCycles(); len(cycles) != 0 {
		t.Fatalf("false cycle: %v", cycles)
	}
}
