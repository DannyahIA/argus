// Package parse is Argus's own source-parsing engine, written from
// scratch on the standard library only. No tree-sitter (or any other
// parser library) is imported.
//
// The design borrows tree-sitter's ideas without its machinery:
//
//   - a generic, table-driven lexer (see lexer.go): each language
//     supplies a Spec table (keywords, operators, comment forms) and
//     gets tokens with 1-based line/column positions;
//   - one hand-written recursive-descent parser per language (with a
//     Pratt expression parser), producing a concrete-syntax-flavoured
//     tree of Node values: declarations, imports/exports and calls are
//     nodes, everything else is consumed and skipped;
//   - error recovery: unrecognised or broken stretches become "error"
//     nodes and the parser synchronises on the next ';' or '}' instead
//     of failing, so a tree is always returned, for any input;
//   - queries: Query collects every node of a kind in document order
//     and Node.Walk visits a tree pre-order.
//
// Deliberately out of scope (unlike tree-sitter): incremental
// re-parsing, GLR ambiguity resolution and a grammar DSL. Grammars
// are ordinary Go code; ambiguity is resolved by lookahead and
// speculative parsing with lexer-state rollback.
package parse

// Node is one node of a parse tree.
//
// Kind is language-defined (for TypeScript: "program", "import",
// "export", "function", "class", "method", "interface", "type_alias",
// "enum", "variable", "arrow_function", "call", "error").
//
// Line and Column are the 1-based position of the node's first token;
// EndLine is the line of its last token. Attrs carries kind-specific
// string attributes and is never nil for nodes the parsers create.
// Children are in document order.
type Node struct {
	Kind     string
	Name     string
	Line     int
	Column   int
	EndLine  int
	Attrs    map[string]string
	Children []*Node
}

// NewNode builds a node with an initialised Attrs map.
func NewNode(kind, name string, line, column int) *Node {
	return &Node{
		Kind:    kind,
		Name:    name,
		Line:    line,
		Column:  column,
		EndLine: line,
		Attrs:   map[string]string{},
	}
}

// Walk visits n and its descendants in pre-order (a node before its
// children, children in document order). A nil receiver or nil fn is
// a no-op.
func (n *Node) Walk(fn func(*Node)) {
	if n == nil || fn == nil {
		return
	}
	fn(n)
	for _, c := range n.Children {
		c.Walk(fn)
	}
}

// Query returns every node of the given kind in the tree rooted at
// root, in document order (pre-order). It returns nil when there is
// no match or root is nil.
func Query(root *Node, kind string) []*Node {
	var out []*Node
	root.Walk(func(n *Node) {
		if n.Kind == kind {
			out = append(out, n)
		}
	})
	return out
}
