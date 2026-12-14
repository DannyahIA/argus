package graph

import (
	"fmt"
	"sort"
	"strings"
)

// Budget bounds how much context is selected for the LLM. The
// defaults are sized for small local models: a short, selective
// context (about 3k tokens of excerpts) instead of the whole repo.
// Token counts are estimated at roughly 4 characters per token.
type Budget struct {
	MaxTokens       int // total excerpt budget, in estimated tokens
	MaxFiles        int
	MaxCharsPerFile int
}

// DefaultBudget is the weak-system default: 5 files, 3,000 chars
// each, about 3,000 tokens in total.
func DefaultBudget() Budget {
	return Budget{MaxTokens: 3000, MaxFiles: 5, MaxCharsPerFile: 3000}
}

func (b Budget) normalized() Budget {
	d := DefaultBudget()
	if b.MaxTokens <= 0 {
		b.MaxTokens = d.MaxTokens
	}
	if b.MaxFiles <= 0 {
		b.MaxFiles = d.MaxFiles
	}
	if b.MaxCharsPerFile <= 0 {
		b.MaxCharsPerFile = d.MaxCharsPerFile
	}
	return b
}

// EstimateTokens approximates the token count of a text excerpt.
func EstimateTokens(chars int) int {
	return (chars + 3) / 4
}

// SelectedFile is one file chosen for the LLM context.
type SelectedFile struct {
	Path    string   `json:"path"`
	Score   int      `json:"score"`
	Chars   int      `json:"chars"` // planned excerpt size
	Reasons []string `json:"reasons"`
	Symbols []string `json:"symbols,omitempty"`
}

// CutFile is a relevant file the budget left out. Reporting the cut
// makes the blind spot explicit: a call just past the cut is
// invisible to the model, and the human should know that.
type CutFile struct {
	Path   string `json:"path"`
	Score  int    `json:"score"`
	Reason string `json:"reason"` // why it was cut: budget limits
}

// Selection is the ranked, budget-bounded context for one review.
type Selection struct {
	Files  []SelectedFile `json:"files"`
	Cut    []CutFile      `json:"cut,omitempty"` // relevant files the budget excluded, ranked
	Tokens int            `json:"tokens"`        // estimated excerpt tokens
	Budget Budget         `json:"budget"`
}

// Select ranks the graph's files and greedily fills the budget.
// seeds maps file paths (relative to the root) to weights — in a
// review these are the files with static findings, weighted by
// severity. Neighbours of seed files (what they call, what calls
// them, same package, imported local packages), entry points and
// well-connected files rank next, so a small model sees how the
// flagged code connects instead of isolated excerpts.
func (g *Graph) Select(seeds map[string]int, budget Budget) Selection {
	budget = budget.normalized()
	scores, reasons := g.scoreFiles(seeds)
	files := g.fileNodes()
	sort.Slice(files, func(i, j int) bool {
		if scores[files[i].File] != scores[files[j].File] {
			return scores[files[i].File] > scores[files[j].File]
		}
		return files[i].File < files[j].File
	})

	// Reserve part of the budget for the graph summary that
	// accompanies the excerpts in the prompt.
	remaining := budget.MaxTokens * 85 / 100
	sel := Selection{Budget: budget}
	selected := map[string]bool{}
	reasonsCut := map[string]string{}
	for _, f := range files {
		if scores[f.File] <= 0 && len(sel.Files) > 0 {
			continue // nothing relevant left; a short context is the point
		}
		if len(sel.Files) >= budget.MaxFiles {
			reasonsCut[f.File] = "file limit reached"
			continue
		}
		if remaining <= 0 {
			continue
		}
		chars := int(f.Size)
		if chars > budget.MaxCharsPerFile {
			chars = budget.MaxCharsPerFile
		}
		if EstimateTokens(chars) > remaining {
			if len(sel.Files) > 0 {
				continue // try a smaller file further down the ranking
			}
			chars = remaining * 4 // always include the top file, truncated
		}
		tokens := EstimateTokens(chars)
		remaining -= tokens
		sel.Tokens += tokens
		selected[f.File] = true
		sel.Files = append(sel.Files, SelectedFile{
			Path: f.File, Score: scores[f.File], Chars: chars,
			Reasons: reasons[f.File], Symbols: g.symbolsInFile(f.File),
		})
	}
	sel.Cut = cutFiles(files, scores, selected, reasonsCut)
	return sel
}

// cutFiles lists everything relevant that did not fit, ranked, with
// the budget limit that excluded each file.
func cutFiles(files []Node, scores map[string]int, selected map[string]bool, reasons map[string]string) []CutFile {
	var cut []CutFile
	for _, f := range files {
		if selected[f.File] || scores[f.File] <= 0 {
			continue
		}
		reason := reasons[f.File]
		if reason == "" {
			reason = "token budget exhausted"
		}
		cut = append(cut, CutFile{Path: f.File, Score: scores[f.File], Reason: reason})
	}
	return cut
}

// FileSize returns the size of a file node, or 0 if unknown.
func (g *Graph) FileSize(path string) int64 {
	n, _ := g.NodeByID("file:" + path)
	return n.Size
}

func (g *Graph) fileNodes() []Node {
	var files []Node
	for _, n := range g.Nodes {
		if n.Kind == KindFile {
			files = append(files, n)
		}
	}
	return files
}

func (g *Graph) symbolsInFile(file string) []string {
	var names []string
	for _, n := range g.Nodes {
		if n.File == file && n.Kind != KindFile && n.Kind != KindPackage {
			names = append(names, n.Name)
		}
	}
	sort.Strings(names)
	return names
}

// scoreFiles computes the ranking score and human-readable reasons
// for every file in the graph.
func (g *Graph) scoreFiles(seeds map[string]int) (map[string]int, map[string][]string) {
	scores := map[string]int{}
	reasonSet := map[string]map[string]bool{}
	add := func(file string, points int, reason string) {
		if file == "" || points == 0 {
			return
		}
		scores[file] += points
		if reasonSet[file] == nil {
			reasonSet[file] = map[string]bool{}
		}
		reasonSet[file][reason] = true
	}

	seedPkgs := map[string]bool{}
	for file, weight := range seeds {
		add(file, 100+10*weight, "static findings")
		if n, ok := g.NodeByID("file:" + file); ok {
			seedPkgs[n.Package] = true
		}
	}
	// Neighbour points are capped per file so a well-connected
	// neighbour never outranks the flagged file itself.
	neighbourSpent := map[string]int{}
	neighbourAdd := func(file string, points int, reason string) {
		if neighbourSpent[file] >= 80 {
			return
		}
		if neighbourSpent[file]+points > 80 {
			points = 80 - neighbourSpent[file]
		}
		neighbourSpent[file] += points
		add(file, points, reason)
	}
	g.scoreNeighbours(seeds, seedPkgs, neighbourAdd)
	g.scoreStructure(add)

	reasons := map[string][]string{}
	for file, set := range reasonSet {
		for r := range set {
			reasons[file] = append(reasons[file], r)
		}
		sort.Strings(reasons[file])
	}
	return scores, reasons
}

// scoreNeighbours rewards files connected to seed files through
// calls, references and local imports.
func (g *Graph) scoreNeighbours(seeds map[string]int, seedPkgs map[string]bool, add func(string, int, string)) {
	symbolFile := map[string]string{}
	for _, n := range g.Nodes {
		if n.Kind != KindPackage && n.Kind != KindFile {
			symbolFile[n.ID] = n.File
		}
	}
	for _, e := range g.Edges {
		fromFile, toFile := symbolFile[e.From], symbolFile[e.To]
		switch e.Kind {
		case EdgeCalls, EdgeReferences:
			if _, seeded := seeds[fromFile]; seeded && toFile != fromFile {
				add(toFile, 40, "called/referenced by flagged code")
			}
			if _, seeded := seeds[toFile]; seeded && fromFile != toFile {
				add(fromFile, 30, "calls/references flagged code")
			}
		case EdgeImports:
			// file -> local package: reward the package's files when
			// a seed file imports it, and importers of seed packages.
			if from, ok := g.NodeByID(e.From); ok && from.Kind == KindFile {
				if _, seeded := seeds[from.File]; seeded {
					if to, ok := g.NodeByID(e.To); ok && !to.External {
						for _, f := range g.filesInPackage(to.Package) {
							add(f, 20, "imported by flagged code")
						}
					}
				}
			}
			if to, ok := g.NodeByID(e.To); ok && seedPkgs[to.Package] {
				if from, ok := g.NodeByID(e.From); ok && from.Kind == KindFile {
					add(from.File, 15, "imports flagged package")
				}
			}
		}
	}
	for _, f := range g.fileNodes() {
		if seedPkgs[f.Package] {
			if _, seeded := seeds[f.File]; !seeded {
				add(f.File, 10, "same package as flagged code")
			}
		}
	}
}

func (g *Graph) filesInPackage(pkgPath string) []string {
	var files []string
	for _, f := range g.fileNodes() {
		if f.Package == pkgPath {
			files = append(files, f.File)
		}
	}
	return files
}

// scoreStructure rewards entry points, exported surface and
// well-connected files, and deprioritises test files.
func (g *Graph) scoreStructure(add func(string, int, string)) {
	degree := g.Degree()
	fileDegree := map[string]int{}
	exported := map[string]int{}
	for _, n := range g.Nodes {
		if n.Kind == KindPackage || n.Kind == KindFile {
			continue
		}
		fileDegree[n.File] += degree[n.ID]
		if n.Exported && !n.Test {
			exported[n.File]++
		}
	}
	for _, entry := range g.EntryPoints() {
		if entry.Name == "main" {
			add(entry.File, 25, "entry point")
		}
	}
	// Hub symbols are where change radiates from; their files earn a
	// small centrality boost so the model sees the load-bearing code.
	for _, hub := range g.TopHubs(10) {
		if hub.Degree > 0 {
			add(hub.Node.File, 5, "hub symbol")
		}
	}
	for _, f := range g.fileNodes() {
		if d := fileDegree[f.File]; d > 0 {
			if d > 30 {
				d = 30
			}
			add(f.File, d, "well connected")
		}
		if e := exported[f.File] * 2; e > 0 {
			if e > 10 {
				e = 10
			}
			add(f.File, e, "exported symbols")
		}
		if f.Test {
			add(f.File, -20, "test file")
		}
	}
}

// ContextSummary renders a compact description of the graph and the
// selection for the LLM prompt. It is capped at about 1,200
// characters so it never crowds out the excerpts on small models.
func (g *Graph) ContextSummary(sel Selection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Graph: %s.\n", g.Summary())

	var pkgs []string
	for _, n := range g.Nodes {
		if n.Kind == KindPackage && !n.External {
			pkgs = append(pkgs, n.Package)
		}
	}
	sort.Strings(pkgs)
	if len(pkgs) > 0 {
		fmt.Fprintf(&b, "Local packages: %s.\n", strings.Join(pkgs, ", "))
	}
	if entries := g.EntryPoints(); len(entries) > 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name+" ("+e.File+")")
			if len(names) >= 6 {
				break
			}
		}
		fmt.Fprintf(&b, "Entry points: %s.\n", strings.Join(names, ", "))
	}
	if len(sel.Files) > 0 {
		b.WriteString("Selected context files (ranked):\n")
		for _, f := range sel.Files {
			fmt.Fprintf(&b, "- %s [%s]", f.Path, strings.Join(f.Reasons, "; "))
			if len(f.Symbols) > 0 {
				fmt.Fprintf(&b, " symbols: %s", strings.Join(f.Symbols, ", "))
			}
			b.WriteString("\n")
		}
	}
	if edges := g.keyEdges(sel, 10); len(edges) > 0 {
		b.WriteString("Key connections: " + strings.Join(edges, "; ") + ".\n")
	}
	if len(sel.Cut) > 0 {
		// The model should know its context is partial, and what
		// kind of thing it cannot see.
		fmt.Fprintf(&b, "Note: %d relevant file(s) were cut by the context budget and are NOT shown.\n", len(sel.Cut))
	}
	out := b.String()
	if len(out) > 1200 {
		out = out[:1200] + "…\n"
	}
	return out
}

// keyEdges lists call/reference edges between symbols in selected
// files, most-observed first.
func (g *Graph) keyEdges(sel Selection, limit int) []string {
	selected := map[string]bool{}
	for _, f := range sel.Files {
		selected[f.Path] = true
	}
	type pair struct {
		text  string
		count int
	}
	seen := map[string]int{}
	for _, e := range g.Edges {
		if e.Kind != EdgeCalls && e.Kind != EdgeReferences {
			continue
		}
		from, okFrom := g.NodeByID(e.From)
		to, okTo := g.NodeByID(e.To)
		if !okFrom || !okTo || !selected[from.File] || !selected[to.File] || from.ID == to.ID {
			continue
		}
		seen[from.Name+" -> "+to.Name] += e.Count
	}
	var pairs []pair
	for text, count := range seen {
		pairs = append(pairs, pair{text, count})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].count != pairs[j].count {
			return pairs[i].count > pairs[j].count
		}
		return pairs[i].text < pairs[j].text
	})
	var out []string
	for _, p := range pairs {
		out = append(out, p.text)
		if len(out) >= limit {
			break
		}
	}
	return out
}
