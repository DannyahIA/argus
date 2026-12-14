package graph

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// RenderText renders a human-readable summary of the graph plus the
// context selection for the given budget. This is the default output
// of `argus graph`.
func RenderText(g *Graph, sel Selection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dependency graph — %s\n", g.Summary())
	if g.ParseErrors > 0 {
		fmt.Fprintf(&b, "Parse errors: %d file(s) skipped\n", g.ParseErrors)
	}
	if len(g.Nodes) == 0 {
		b.WriteString("\nNo Go files found.\n")
		return b.String()
	}

	b.WriteString("\nPackages:\n")
	for _, line := range g.packageLines() {
		b.WriteString(line + "\n")
	}
	writeEntryPoints(&b, g)
	writeHubs(&b, g)
	if imports := g.importLines(); len(imports) > 0 {
		b.WriteString("\nLocal imports:\n")
		for _, line := range imports {
			b.WriteString(line + "\n")
		}
	}
	writeCycles(&b, g)
	writeSelection(&b, sel)
	return b.String()
}

func writeEntryPoints(b *strings.Builder, g *Graph) {
	entries := g.EntryPoints()
	if len(entries) == 0 {
		return
	}
	b.WriteString("\nEntry points:\n")
	for i, e := range entries {
		if i >= 10 {
			fmt.Fprintf(b, "  … and %d more\n", len(entries)-10)
			break
		}
		fmt.Fprintf(b, "  %s (%s:%d)\n", e.Name, e.File, e.Line)
	}
}

// writeHubs lists the most central symbols and packages: the
// load-bearing code where change radiates from.
func writeHubs(b *strings.Builder, g *Graph) {
	hubs := g.TopHubs(15)
	if len(hubs) > 0 {
		b.WriteString("\nHub symbols (centrality):\n")
		for _, h := range hubs {
			fmt.Fprintf(b, "  %-40s degree %-3d (in %d, out %d) %s:%d\n",
				h.Node.Name, h.Degree, h.In, h.Out, h.Node.File, h.Node.Line)
		}
	}
	pkgs := g.PackageCentrality()
	if len(pkgs) > 0 {
		b.WriteString("\nHub packages (centrality):\n")
		for i, h := range pkgs {
			if i >= 10 {
				break
			}
			fmt.Fprintf(b, "  %-55s degree %-3d (in %d, out %d)\n",
				h.Node.Package, h.Degree, h.In, h.Out)
		}
	}
}

func writeCycles(b *strings.Builder, g *Graph) {
	cycles := g.ImportCycles()
	if len(cycles) == 0 {
		return
	}
	b.WriteString("\nImport cycles:\n")
	for _, cycle := range cycles {
		fmt.Fprintf(b, "  %s -> %s\n", strings.Join(cycle, " -> "), cycle[0])
	}
}

func writeSelection(b *strings.Builder, sel Selection) {
	fmt.Fprintf(b, "\nSelected LLM context (budget %d tokens, %d files max; estimated %d tokens):\n",
		sel.Budget.MaxTokens, sel.Budget.MaxFiles, sel.Tokens)
	if len(sel.Files) == 0 {
		b.WriteString("  (nothing selected)\n")
	}
	for _, f := range sel.Files {
		fmt.Fprintf(b, "  %-45s score %-4d %s\n", f.Path, f.Score, strings.Join(f.Reasons, "; "))
	}
	if len(sel.Cut) > 0 {
		// The blind spot, explicit: relevant files the budget cut.
		fmt.Fprintf(b, "\nCut by budget (%d relevant file(s) not shown to the model):\n", len(sel.Cut))
		for i, f := range sel.Cut {
			if i >= 20 {
				fmt.Fprintf(b, "  … and %d more\n", len(sel.Cut)-20)
				break
			}
			fmt.Fprintf(b, "  %-45s score %-4d %s\n", f.Path, f.Score, f.Reason)
		}
	}
}

// packageLines summarises each local package: files and symbols.
func (g *Graph) packageLines() []string {
	type agg struct{ files, symbols int }
	byPkg := map[string]*agg{}
	for _, n := range g.Nodes {
		if n.Kind == KindPackage && n.External {
			continue
		}
		if n.Package == "" {
			continue
		}
		if byPkg[n.Package] == nil {
			byPkg[n.Package] = &agg{}
		}
		if n.Kind == KindFile {
			byPkg[n.Package].files++
		} else if n.Kind != KindPackage {
			byPkg[n.Package].symbols++
		}
	}
	var pkgs []string
	for p := range byPkg {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	var lines []string
	for _, p := range pkgs {
		lines = append(lines, fmt.Sprintf("  %-55s %d files, %d symbols", p, byPkg[p].files, byPkg[p].symbols))
	}
	return lines
}

// importLines lists package -> package import edges between local
// packages, plus a count of external imports per package.
func (g *Graph) importLines() []string {
	local := map[string][]string{}
	external := map[string]int{}
	for _, e := range g.Edges {
		if e.Kind != EdgeImports {
			continue
		}
		from, okFrom := g.NodeByID(e.From)
		to, okTo := g.NodeByID(e.To)
		if !okFrom || !okTo || from.Kind != KindPackage {
			continue
		}
		if to.External {
			external[from.Package]++
		} else if from.Package != to.Package {
			local[from.Package] = append(local[from.Package], to.Package)
		}
	}
	var pkgs []string
	for p := range local {
		pkgs = append(pkgs, p)
	}
	for p := range external {
		if _, seen := local[p]; !seen {
			pkgs = append(pkgs, p)
		}
	}
	sort.Strings(pkgs)
	var lines []string
	for _, p := range pkgs {
		targets := append([]string{}, local[p]...)
		sort.Strings(targets)
		line := "  " + p
		if len(targets) > 0 {
			line += " -> " + strings.Join(targets, ", ")
		}
		if external[p] > 0 {
			line += fmt.Sprintf(" (+%d external)", external[p])
		}
		lines = append(lines, line)
	}
	return lines
}

// RenderJSON renders the graph, selection, hubs and cycles as
// indented JSON.
func RenderJSON(g *Graph, sel Selection) (string, error) {
	payload := struct {
		Graph        *Graph     `json:"graph"`
		Selection    Selection  `json:"selection"`
		Hubs         []Hub      `json:"hubs,omitempty"`
		PackageHubs  []Hub      `json:"package_hubs,omitempty"`
		ImportCycles [][]string `json:"import_cycles,omitempty"`
	}{
		Graph: g, Selection: sel,
		Hubs: g.TopHubs(15), PackageHubs: g.PackageCentrality(),
		ImportCycles: g.ImportCycles(),
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// RenderDOT renders the graph in Graphviz DOT format, so it can be
// pasted into any DOT viewer for an Obsidian-style picture of how
// the codebase connects.
func RenderDOT(g *Graph) string {
	var b strings.Builder
	b.WriteString("digraph argus {\n  rankdir=LR;\n  node [fontsize=10];\n")
	for _, n := range g.Nodes {
		shape := "ellipse"
		switch n.Kind {
		case KindPackage:
			shape = "box"
		case KindFile:
			shape = "note"
		case KindType:
			shape = "diamond"
		}
		label := n.Name
		if n.Kind == KindPackage {
			label = n.Package
		}
		fmt.Fprintf(&b, "  %q [label=%q, shape=%s];\n", n.ID, label, shape)
	}
	for _, e := range g.Edges {
		fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", e.From, e.To, e.Kind)
	}
	b.WriteString("}\n")
	return b.String()
}
