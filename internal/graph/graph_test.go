package graph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFixture creates a small multi-package Go project:
//
//	example.com/app (main) -> example.com/app/store -> example.com/app/model
//	main also uses fmt (external) and a method on store.Store.
func writeFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.23\n",
		"main.go": `package main

import (
	"fmt"

	"example.com/app/store"
)

func main() {
	s := store.New()
	fmt.Println(run(s))
}

func run(s *store.Store) string {
	return s.Get("key")
}
`,
		"store/store.go": `package store

import "example.com/app/model"

// Store wraps a model.Item.
type Store struct {
	item model.Item
}

func New() *Store { return &Store{} }

func (s *Store) Get(key string) string {
	return s.item.Describe()
}
`,
		"model/model.go": `package model

// Item is a stored thing.
type Item struct {
	Name string
}

func (i Item) Describe() string { return i.Name }
`,
		"model/model_test.go": `package model

import "testing"

func TestDescribe(t *testing.T) {}
`,
	}
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func hasEdge(g *Graph, from, to, kind string) bool {
	for _, e := range g.Edges {
		if e.From == from && e.To == to && e.Kind == kind {
			return true
		}
	}
	return false
}

func TestBuildExtractsPackagesSymbolsAndEdges(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if g.ParseErrors != 0 {
		t.Errorf("ParseErrors = %d, want 0", g.ParseErrors)
	}
	for _, id := range []string{
		"pkg:example.com/app|main",
		"pkg:example.com/app/store|store",
		"pkg:fmt|fmt",
		"file:main.go",
		"sym:example.com/app.main",
		"sym:example.com/app.run",
		"sym:example.com/app/store.Store",
		"sym:example.com/app/store.Store.Get",
		"sym:example.com/app/model.Item.Describe",
	} {
		if _, ok := g.NodeByID(id); !ok {
			t.Errorf("missing node %s", id)
		}
	}
	edges := []struct{ from, to, kind string }{
		{"file:main.go", "pkg:example.com/app/store|store", EdgeImports},
		{"file:main.go", "pkg:fmt|fmt", EdgeImports},
		{"sym:example.com/app.main", "sym:example.com/app/store.New", EdgeCalls},
		{"sym:example.com/app.main", "sym:example.com/app.run", EdgeCalls},
		// Method call through a typed parameter.
		{"sym:example.com/app.run", "sym:example.com/app/store.Store.Get", EdgeCalls},
		// Method call through a struct field (s.item.Describe()).
		{"sym:example.com/app/store.Store.Get", "sym:example.com/app/model.Item.Describe", EdgeCalls},
		// Type reference in a struct field.
		{"sym:example.com/app/store.Store", "sym:example.com/app/model.Item", EdgeReferences},
		{"file:store/store.go", "sym:example.com/app/store.Store", EdgeDefines},
	}
	for _, e := range edges {
		if !hasEdge(g, e.from, e.to, e.kind) {
			t.Errorf("missing edge %s -%s-> %s", e.from, e.kind, e.to)
		}
	}
	if ext, ok := g.NodeByID("pkg:fmt|fmt"); !ok || !ext.External {
		t.Errorf("fmt package should be marked external: %+v", ext)
	}
}

func TestBuildEmptyTree(t *testing.T) {
	g, err := Build(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 0 {
		t.Errorf("expected empty graph, got %d nodes", len(g.Nodes))
	}
	if out := RenderText(g, g.Select(nil, DefaultBudget())); !strings.Contains(out, "No Go files") {
		t.Errorf("expected no-Go-files note, got:\n%s", out)
	}
}

func TestSelectRanksSeedsAndNeighboursWithinBudget(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	sel := g.Select(map[string]int{"main.go": 2}, Budget{MaxTokens: 3000, MaxFiles: 5, MaxCharsPerFile: 3000})
	if len(sel.Files) == 0 || sel.Files[0].Path != "main.go" {
		t.Fatalf("seed file should rank first, got %+v", sel.Files)
	}
	paths := map[string]bool{}
	for _, f := range sel.Files {
		paths[f.Path] = true
	}
	if !paths["store/store.go"] {
		t.Errorf("neighbour store/store.go should be selected, got %+v", sel.Files)
	}
	if sel.Tokens > sel.Budget.MaxTokens {
		t.Errorf("selection tokens %d exceed budget %d", sel.Tokens, sel.Budget.MaxTokens)
	}
	summary := g.ContextSummary(sel)
	for _, want := range []string{"Local packages:", "Entry points:", "main.go", "run -> Store.Get"} {
		if !strings.Contains(summary, want) {
			t.Errorf("context summary missing %q\n--- summary ---\n%s", want, summary)
		}
	}
	if len(summary) > 1300 {
		t.Errorf("context summary too long for small models: %d chars", len(summary))
	}
}

func TestSelectRespectsTinyBudget(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	sel := g.Select(map[string]int{"main.go": 1}, Budget{MaxTokens: 20, MaxFiles: 5, MaxCharsPerFile: 3000})
	if len(sel.Files) != 1 {
		t.Fatalf("tiny budget should select exactly the top file, got %+v", sel.Files)
	}
	if sel.Tokens > 20 {
		t.Errorf("tokens %d exceed tiny budget 20", sel.Tokens)
	}
}

func TestRenderFormats(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	sel := g.Select(nil, DefaultBudget())
	text := RenderText(g, sel)
	for _, want := range []string{"Dependency graph", "Packages:", "example.com/app/store", "Selected LLM context"} {
		if !strings.Contains(text, want) {
			t.Errorf("text render missing %q\n--- text ---\n%s", want, text)
		}
	}
	js, err := RenderJSON(g, sel)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `"kind": "package"`) || !strings.Contains(js, `"selection"`) {
		t.Errorf("JSON render missing graph/selection:\n%s", js)
	}
	dot := RenderDOT(g)
	if !strings.HasPrefix(dot, "digraph argus {") || !strings.Contains(dot, `"sym:example.com/app.main" -> "sym:example.com/app.run"`) {
		t.Errorf("DOT render unexpected:\n%s", dot)
	}
}

func TestEntryPointsFindsMain(t *testing.T) {
	g, err := Build(writeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	entries := g.EntryPoints()
	if len(entries) == 0 || entries[0].Name != "main" {
		t.Fatalf("expected main as first entry point, got %+v", entries)
	}
}
