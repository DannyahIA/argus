package graph

import (
	"fmt"
	"sort"
	"strings"
)

// Hub is a node ranked by centrality: how much of the codebase
// connects through it. Degree counts call/reference/import edges
// (weighted by observations); In and Out split the direction, so a
// hub everyone calls (high In) reads differently from one that calls
// everything (high Out).
type Hub struct {
	Node   Node `json:"node"`
	Degree int  `json:"degree"`
	In     int  `json:"in"`
	Out    int  `json:"out"`
}

// Centrality ranks symbol nodes by degree, most connected first.
// Ties break by node ID so the output is deterministic.
func (g *Graph) Centrality() []Hub {
	return g.hubs(func(n Node) bool {
		return n.Kind != KindPackage && n.Kind != KindFile
	})
}

// PackageCentrality ranks local package nodes by degree.
func (g *Graph) PackageCentrality() []Hub {
	return g.hubs(func(n Node) bool {
		return n.Kind == KindPackage && !n.External
	})
}

func (g *Graph) hubs(keep func(Node) bool) []Hub {
	in := map[string]int{}
	out := map[string]int{}
	for _, e := range g.Edges {
		if e.Kind == EdgeContains || e.Kind == EdgeDefines {
			continue
		}
		out[e.From] += e.Count
		in[e.To] += e.Count
	}
	var hubs []Hub
	for _, n := range g.Nodes {
		if !keep(n) {
			continue
		}
		hubs = append(hubs, Hub{Node: n, Degree: in[n.ID] + out[n.ID], In: in[n.ID], Out: out[n.ID]})
	}
	sort.Slice(hubs, func(i, j int) bool {
		if hubs[i].Degree != hubs[j].Degree {
			return hubs[i].Degree > hubs[j].Degree
		}
		return hubs[i].Node.ID < hubs[j].Node.ID
	})
	return hubs
}

// TopHubs returns the n most central symbols.
func (g *Graph) TopHubs(n int) []Hub {
	hubs := g.Centrality()
	if len(hubs) > n {
		hubs = hubs[:n]
	}
	return hubs
}

// ImportCycles returns import cycles between local packages, each as
// a list of package paths in cycle order (the last imports the
// first). Go forbids import cycles at compile time, so a cycle here
// means the tree does not build as-is. The external test pattern
// (package foo_test importing foo) is not a cycle and is excluded.
func (g *Graph) ImportCycles() [][]string {
	adj, self := g.packageAdjacency()
	t := &tarjan{adj: adj, index: map[string]int{}, low: map[string]int{}, onStack: map[string]bool{}}
	var pkgs []string
	for p := range adj {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		if _, visited := t.index[p]; !visited {
			t.strongConnect(p)
		}
	}
	var cycles [][]string
	for _, comp := range t.components {
		if len(comp) > 1 || self[comp[0]] {
			sort.Strings(comp)
			cycles = append(cycles, comp)
		}
	}
	sort.Slice(cycles, func(i, j int) bool {
		return strings.Join(cycles[i], " ") < strings.Join(cycles[j], " ")
	})
	return cycles
}

// packageAdjacency builds package -> imported local packages edges,
// plus which packages import themselves.
func (g *Graph) packageAdjacency() (map[string][]string, map[string]bool) {
	adj := map[string][]string{}
	seen := map[string]map[string]bool{}
	self := map[string]bool{}
	for _, e := range g.Edges {
		if e.Kind != EdgeImports {
			continue
		}
		from, okFrom := g.NodeByID(e.From)
		to, okTo := g.NodeByID(e.To)
		if !okFrom || !okTo || from.Kind != KindPackage || to.External {
			continue
		}
		if from.Package == to.Package {
			self[from.Package] = true
		}
		if seen[from.Package] == nil {
			seen[from.Package] = map[string]bool{}
		}
		if !seen[from.Package][to.Package] {
			seen[from.Package][to.Package] = true
			adj[from.Package] = append(adj[from.Package], to.Package)
		}
	}
	for p := range adj {
		sort.Strings(adj[p])
	}
	return adj, self
}

// tarjan finds strongly connected components (Tarjan's algorithm).
type tarjan struct {
	adj        map[string][]string
	index      map[string]int
	low        map[string]int
	onStack    map[string]bool
	stack      []string
	counter    int
	components [][]string
}

func (t *tarjan) strongConnect(v string) {
	t.index[v], t.low[v] = t.counter, t.counter
	t.counter++
	t.stack = append(t.stack, v)
	t.onStack[v] = true
	for _, w := range t.adj[v] {
		if _, visited := t.index[w]; !visited {
			t.strongConnect(w)
			if t.low[w] < t.low[v] {
				t.low[v] = t.low[w]
			}
		} else if t.onStack[w] && t.index[w] < t.low[v] {
			t.low[v] = t.index[w]
		}
	}
	if t.low[v] != t.index[v] {
		return
	}
	var comp []string
	for {
		w := t.stack[len(t.stack)-1]
		t.stack = t.stack[:len(t.stack)-1]
		t.onStack[w] = false
		comp = append(comp, w)
		if w == v {
			break
		}
	}
	t.components = append(t.components, comp)
}

// ImpactNode is a dependent symbol at a given BFS depth from the
// queried symbol (1 = calls/references it directly).
type ImpactNode struct {
	Node  Node `json:"node"`
	Depth int  `json:"depth"`
}

// Impact is the blast radius of changing one symbol: who depends on
// it (directly and transitively) and what it depends on.
type Impact struct {
	Symbol       Node         `json:"symbol"`
	Direct       []Node       `json:"direct_dependents"`
	Transitive   []ImpactNode `json:"transitive_dependents,omitempty"`
	Dependencies []Node       `json:"dependencies"`
	Note         string       `json:"note"`
}

// ResolveSymbol finds the symbol a user query names: an exact node
// ID, an exact symbol name (including Type.Method), or a
// package-qualified suffix like "store.New". When several symbols
// share the name, it returns them as candidates instead of guessing.
func (g *Graph) ResolveSymbol(query string) (Node, []Node, error) {
	if n, ok := g.NodeByID(query); ok && n.Kind != KindPackage && n.Kind != KindFile {
		return n, nil, nil
	}
	var exact, suffix []Node
	for _, n := range g.Nodes {
		if n.Kind == KindPackage || n.Kind == KindFile {
			continue
		}
		if n.Name == query {
			exact = append(exact, n)
		} else if strings.HasSuffix(n.ID, "."+query) || strings.HasSuffix(n.Package+"."+n.Name, query) {
			suffix = append(suffix, n)
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = suffix
	}
	switch len(matches) {
	case 1:
		return matches[0], nil, nil
	case 0:
		return Node{}, g.suggestSymbols(query), fmt.Errorf("symbol %q not found", query)
	default:
		sort.Slice(matches, func(i, j int) bool { return matches[i].ID < matches[j].ID })
		return Node{}, matches, fmt.Errorf("symbol %q is ambiguous (%d matches)", query, len(matches))
	}
}

// suggestSymbols returns near matches for a failed lookup:
// case-insensitive substring matches on the symbol name.
func (g *Graph) suggestSymbols(query string) []Node {
	lower := strings.ToLower(query)
	var out []Node
	for _, n := range g.Nodes {
		if n.Kind == KindPackage || n.Kind == KindFile {
			continue
		}
		name := strings.ToLower(n.Name)
		if strings.Contains(name, lower) {
			out = append(out, n)
			continue
		}
		// Typo tolerance: a name part contained in the query
		// ("Selectt" -> Graph.Select) still suggests the symbol.
		for _, part := range strings.Split(name, ".") {
			if len(part) >= 3 && strings.Contains(lower, part) {
				out = append(out, n)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

const impactNote = "Note: call resolution is heuristic (no type checking); some callers may be missing."

// ImpactOf computes the blast radius of the named symbol.
// Dependents are followed transitively up to depth levels
// (depth < 1 means direct only). Only call/reference edges count:
// containment and imports would drown the signal.
func (g *Graph) ImpactOf(query string, depth int) (*Impact, []Node, error) {
	symbol, candidates, err := g.ResolveSymbol(query)
	if err != nil {
		return nil, candidates, err
	}
	if depth < 1 {
		depth = 1
	}
	dependentsOf, dependenciesOf := g.callAdjacency()
	impact := &Impact{Symbol: symbol, Note: impactNote}
	impact.Direct, impact.Transitive = g.dependents(symbol.ID, dependentsOf, depth)
	for _, id := range dependenciesOf[symbol.ID] {
		if id == symbol.ID {
			continue
		}
		node, _ := g.NodeByID(id)
		impact.Dependencies = append(impact.Dependencies, node)
	}
	sortNodes(impact.Direct)
	sortNodes(impact.Dependencies)
	sort.Slice(impact.Transitive, func(i, j int) bool {
		if impact.Transitive[i].Depth != impact.Transitive[j].Depth {
			return impact.Transitive[i].Depth < impact.Transitive[j].Depth
		}
		return impact.Transitive[i].Node.ID < impact.Transitive[j].Node.ID
	})
	return impact, nil, nil
}

// callAdjacency maps callee -> callers and caller -> callees over
// call/reference edges.
func (g *Graph) callAdjacency() (dependentsOf, dependenciesOf map[string][]string) {
	dependentsOf = map[string][]string{}
	dependenciesOf = map[string][]string{}
	for _, e := range g.Edges {
		if e.Kind != EdgeCalls && e.Kind != EdgeReferences {
			continue
		}
		dependentsOf[e.To] = appendUnique(dependentsOf[e.To], e.From)
		dependenciesOf[e.From] = appendUnique(dependenciesOf[e.From], e.To)
	}
	return dependentsOf, dependenciesOf
}

// dependents walks reverse call edges breadth-first up to depth.
func (g *Graph) dependents(root string, dependentsOf map[string][]string, depth int) (direct []Node, transitive []ImpactNode) {
	visited := map[string]bool{root: true}
	frontier := []string{root}
	for d := 1; d <= depth && len(frontier) > 0; d++ {
		var next []string
		for _, id := range frontier {
			for _, dep := range dependentsOf[id] {
				if visited[dep] {
					continue
				}
				visited[dep] = true
				next = append(next, dep)
				node, _ := g.NodeByID(dep)
				if d == 1 {
					direct = append(direct, node)
				} else {
					transitive = append(transitive, ImpactNode{Node: node, Depth: d})
				}
			}
		}
		frontier = next
	}
	return direct, transitive
}

func appendUnique(list []string, s string) []string {
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

func sortNodes(nodes []Node) {
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
}

// RenderImpactText renders an Impact as human-readable text.
func RenderImpactText(imp *Impact) string {
	var b strings.Builder
	s := imp.Symbol
	fmt.Fprintf(&b, "Impact of %s (%s, %s:%d)\n", s.Name, s.Package, s.File, s.Line)
	fmt.Fprintf(&b, "\nDirect dependents (%d):\n", len(imp.Direct))
	writeImpactNodes(&b, imp.Direct)
	if len(imp.Transitive) > 0 {
		fmt.Fprintf(&b, "\nTransitive dependents (%d):\n", len(imp.Transitive))
		for _, t := range imp.Transitive {
			fmt.Fprintf(&b, "  [depth %d] %s (%s:%d)\n", t.Depth, t.Node.Name, t.Node.File, t.Node.Line)
		}
	}
	fmt.Fprintf(&b, "\nDepends on (%d):\n", len(imp.Dependencies))
	writeImpactNodes(&b, imp.Dependencies)
	b.WriteString("\n" + imp.Note + "\n")
	return b.String()
}

func writeImpactNodes(b *strings.Builder, nodes []Node) {
	if len(nodes) == 0 {
		b.WriteString("  (none)\n")
		return
	}
	for _, n := range nodes {
		fmt.Fprintf(b, "  %s (%s:%d)\n", n.Name, n.File, n.Line)
	}
}
