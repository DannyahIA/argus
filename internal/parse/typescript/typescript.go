// Package typescript parses TypeScript (and, with tsx=true, TSX)
// into parse.Node trees using Argus's own engine (see package
// parse): a table-driven lexer plus a recursive-descent parser with
// a Pratt expression parser and error recovery. Standard library
// only; no tree-sitter.
//
// Node kinds: "program", "import", "export", "function", "class",
// "method", "interface", "type_alias", "enum", "variable",
// "arrow_function", "call", "error".
//
// Shape decisions the graph integration relies on:
//
//   - A variable whose initializer is an arrow function or function
//     expression stays a "variable" node (Attrs["exported"] on it)
//     with the arrow_function/function as its child; the child's
//     Name is the variable name when the function is anonymous.
//   - Every export form also yields an "export" node (Name is the
//     exported name or "default", Attrs["source"] the re-export
//     specifier or ""), as a sibling before the declaration node,
//     which itself carries Attrs["exported"]="true".
//   - Methods are children of their class. Constructors are methods
//     named "constructor"; getters/setters are methods named
//     "get"/"set" with the property name in Attrs["property"]. A
//     class field initialized with an arrow/function is a method
//     named after the field, containing the arrow_function child.
//   - Calls are nested: a call node's children are the calls (and
//     arrow/function nodes) inside its callee and arguments, and a
//     call sits under the function/method/arrow that contains it, or
//     under "program" at top level. Class-field initializer calls
//     that are not arrows sit directly under the class.
//   - JSX produces no node of its own; calls in attribute values,
//     expression containers and children are captured in place.
//   - Namespaces, declare module/global blocks and interface bodies
//     are skipped (balanced) without nodes. Type annotations are
//     parsed and discarded. Anything unrecognised becomes an "error"
//     node and parsing resynchronises on the next ';' or '}'.
//
// Parse never panics and never loops forever, on any input.
package typescript

import (
	"strings"

	"github.com/DannyahIA/argus/internal/parse"
)

// spec is the lexer table for TypeScript. Keywords are reported as
// such but the parser still treats most of them contextually, since
// words like "type", "get" or "async" are legal identifiers.
var spec = parse.Spec{
	Keywords: map[string]bool{
		"abstract": true, "any": true, "as": true, "async": true,
		"await": true, "boolean": true, "break": true, "case": true,
		"catch": true, "class": true, "const": true, "continue": true,
		"debugger": true, "declare": true, "default": true,
		"delete": true, "do": true, "else": true, "enum": true,
		"export": true, "extends": true, "false": true,
		"finally": true, "for": true, "from": true, "function": true,
		"get": true, "if": true, "implements": true, "import": true,
		"in": true, "infer": true, "instanceof": true,
		"interface": true, "keyof": true, "let": true, "module": true,
		"namespace": true, "never": true, "new": true, "null": true,
		"number": true, "object": true, "of": true, "private": true,
		"protected": true, "public": true, "readonly": true,
		"return": true, "satisfies": true, "set": true, "static": true,
		"string": true, "super": true, "switch": true, "symbol": true,
		"this": true, "throw": true, "true": true, "try": true,
		"type": true, "typeof": true, "undefined": true,
		"unknown": true, "var": true, "void": true, "while": true,
		"with": true, "yield": true,
	},
	Operators: []string{
		">>>=", ">>>", "...", "**=", "&&=", "||=", "??=",
		"===", "!==", "<<=", ">>=", "**", "=>", "?.", "??",
		"&&", "||", "++", "--", "+=", "-=", "*=", "/=", "%=",
		"&=", "|=", "^=", "<<", ">>", "<=", ">=", "==", "!=",
	},
	LineComment:      "//",
	BlockComment:     [2]string{"/*", "*/"},
	RegexLiterals:    true,
	TemplateLiterals: true,
	HashIdent:        true,
}

const maxDepth = 400

type parser struct {
	lex   *parse.Lexer
	tsx   bool
	tok   parse.Token
	valid bool
	last  parse.Token // last consumed token
	count int         // tokens consumed (progress guard)
	depth int
	noIn  int // >0 while parsing a for-loop initializer ('in' is not binary)
}

// Parse parses TypeScript source (TSX when tsx is true) and returns
// the "program" root. It always returns a tree.
func Parse(src string, tsx bool) (root *parse.Node) {
	root = parse.NewNode("program", "", 1, 1)
	p := &parser{lex: parse.NewLexer(src, spec), tsx: tsx}
	defer func() {
		if r := recover(); r != nil {
			err := parse.NewNode("error", "", p.last.Line, p.last.Column)
			err.Attrs["message"] = "internal parser recovery"
			root.Children = append(root.Children, err)
		}
		if root.EndLine < 1 {
			root.EndLine = 1
		}
	}()
	root.Children = p.parseStatements(false)
	root.EndLine = p.last.EndLine
	if root.EndLine < 1 {
		root.EndLine = 1
	}
	return root
}

// --- token stream -------------------------------------------------

func (p *parser) peek() parse.Token {
	if !p.valid {
		p.tok = p.lex.Next()
		p.valid = true
	}
	return p.tok
}

func (p *parser) next() parse.Token {
	t := p.peek()
	p.valid = false
	p.last = t
	p.count++
	return t
}

// at reports whether the next token is the given punctuation or word.
func (p *parser) at(text string) bool {
	t := p.peek()
	if t.Text != text {
		return false
	}
	return t.Kind == parse.TokPunct || t.Kind == parse.TokIdent || t.Kind == parse.TokKeyword
}

func (p *parser) atEOF() bool { return p.peek().Kind == parse.TokEOF }

// atIdentLike reports whether the next token can act as a name.
func (p *parser) atIdentLike() bool {
	k := p.peek().Kind
	return k == parse.TokIdent || k == parse.TokKeyword
}

func (p *parser) eat(text string) bool {
	if p.at(text) {
		p.next()
		return true
	}
	return false
}

func (p *parser) eatSemi() { p.eat(";") }

type snapshot struct {
	lex   parse.State
	tok   parse.Token
	valid bool
	last  parse.Token
	count int
	noIn  int
}

func (p *parser) snap() snapshot {
	return snapshot{lex: p.lex.Snapshot(), tok: p.tok, valid: p.valid, last: p.last, count: p.count, noIn: p.noIn}
}

func (p *parser) restore(s snapshot) {
	p.lex.Restore(s.lex)
	p.tok, p.valid, p.last, p.count, p.noIn = s.tok, s.valid, s.last, s.count, s.noIn
}

// lookahead returns the text of the token n positions ahead (0 is
// the next token), without consuming anything.
func (p *parser) lookahead(n int) string {
	s := p.snap()
	defer p.restore(s)
	var t parse.Token
	for i := 0; i <= n; i++ {
		t = p.next()
	}
	return t.Text
}

// --- node helpers -------------------------------------------------

func mkNode(kind, name string, tok parse.Token) *parse.Node {
	return parse.NewNode(kind, name, tok.Line, tok.Column)
}

func (p *parser) finish(n *parse.Node) *parse.Node {
	if p.last.EndLine > n.EndLine {
		n.EndLine = p.last.EndLine
	}
	return n
}

func (p *parser) errorNode(tok parse.Token, msg string) *parse.Node {
	n := mkNode("error", tok.Text, tok)
	n.Attrs["message"] = msg
	return n
}

// synchronize skips tokens up to and including the next ';', or up
// to (not including) the next '}', whichever comes first.
func (p *parser) synchronize() {
	for !p.atEOF() {
		if p.at("}") {
			return
		}
		if p.eat(";") {
			return
		}
		p.next()
	}
}

// --- statements ---------------------------------------------------

// parseStatements parses a statement list. With untilBrace it stops
// before the closing '}' (the caller consumes it); otherwise it runs
// to EOF and stray '}' become error nodes.
func (p *parser) parseStatements(untilBrace bool) []*parse.Node {
	var out []*parse.Node
	for !p.atEOF() {
		if p.at("}") {
			if untilBrace {
				break
			}
			out = append(out, p.errorNode(p.peek(), "unexpected }"))
			p.next()
			continue
		}
		before := p.count
		out = append(out, p.parseStatement()...)
		if p.count == before {
			// Progress guard: never spin on a token no rule ate.
			out = append(out, p.errorNode(p.peek(), "unrecognised input"))
			p.next()
		}
	}
	return out
}

// parseBlock parses '{' statements '}' and returns the inner nodes.
func (p *parser) parseBlock() []*parse.Node {
	if !p.eat("{") {
		return nil
	}
	nodes := p.parseStatements(true)
	p.eat("}")
	return nodes
}

func (p *parser) parseStatement() []*parse.Node {
	if p.depth > maxDepth {
		n := p.errorNode(p.peek(), "nesting too deep")
		p.next()
		return []*parse.Node{n}
	}
	p.depth++
	defer func() { p.depth-- }()

	if p.eat(";") {
		return nil
	}
	if p.at("{") {
		return p.parseBlock()
	}
	if p.at("@") {
		decorators := p.parseDecorators()
		nodes := p.parseStatement()
		attachDecorators(decorators, nodes)
		return nodes
	}
	if p.at("import") && p.lookahead(1) != "(" && p.lookahead(1) != "." {
		return []*parse.Node{p.parseImport()}
	}
	if p.at("export") {
		return p.parseExport()
	}
	if nodes, handled := p.parseDeclaration(false); handled {
		return nodes
	}

	switch {
	case p.at("if"):
		p.next()
		nodes := p.parseParenExpr()
		nodes = append(nodes, p.parseStatement()...)
		if p.eat("else") {
			nodes = append(nodes, p.parseStatement()...)
		}
		return nodes
	case p.at("for"):
		return p.parseFor()
	case p.at("while"):
		p.next()
		nodes := p.parseParenExpr()
		return append(nodes, p.parseStatement()...)
	case p.at("do"):
		p.next()
		nodes := p.parseStatement()
		if p.eat("while") {
			nodes = append(nodes, p.parseParenExpr()...)
		}
		p.eatSemi()
		return nodes
	case p.at("switch"):
		p.next()
		nodes := p.parseParenExpr()
		if p.eat("{") {
			for !p.atEOF() && !p.at("}") {
				if p.eat("case") {
					nodes = append(nodes, p.parseExpr().nodes...)
					p.eat(":")
				} else if p.eat("default") {
					p.eat(":")
				} else {
					before := p.count
					nodes = append(nodes, p.parseStatement()...)
					if p.count == before {
						p.next()
					}
				}
			}
			p.eat("}")
		}
		return nodes
	case p.at("try"):
		p.next()
		nodes := p.parseBlock()
		if p.eat("catch") {
			if p.eat("(") {
				// Binding: name or pattern, no type in practice.
				_, bindNodes := p.parseBindingTarget()
				nodes = append(nodes, bindNodes...)
				p.eat(")")
			}
			nodes = append(nodes, p.parseBlock()...)
		}
		if p.eat("finally") {
			nodes = append(nodes, p.parseBlock()...)
		}
		return nodes
	case p.at("return"), p.at("throw"):
		kw := p.next()
		var nodes []*parse.Node
		// ASI: an expression on the next line is a new statement
		// after return (throw requires same-line in real TS too).
		if !p.at(";") && !p.at("}") && !p.atEOF() && p.peek().Line == kw.Line {
			nodes = p.parseSequence()
		}
		p.eatSemi()
		return nodes
	case p.at("break"), p.at("continue"):
		kw := p.next()
		if p.atIdentLike() && p.peek().Line == kw.Line {
			p.next() // label
		}
		p.eatSemi()
		return nil
	case p.at("debugger"):
		p.next()
		p.eatSemi()
		return nil
	case p.at("with"):
		p.next()
		nodes := p.parseParenExpr()
		return append(nodes, p.parseStatement()...)
	}

	// Labelled statement: ident ':' statement.
	if p.peek().Kind == parse.TokIdent && p.lookahead(1) == ":" {
		p.next()
		p.next()
		return p.parseStatement()
	}

	// Expression statement.
	nodes := p.parseSequence()
	p.eatSemi()
	return nodes
}

// parseSequence parses expr (',' expr)* — the comma operator,
// valid in statement, return/throw and for-loop positions.
func (p *parser) parseSequence() []*parse.Node {
	nodes := p.parseExpr().nodes
	for p.eat(",") {
		nodes = append(nodes, p.parseAssignment().nodes...)
	}
	return nodes
}

func (p *parser) parseParenExpr() []*parse.Node {
	if !p.eat("(") {
		return nil
	}
	nodes := p.parseExpr().nodes
	for p.eat(",") {
		nodes = append(nodes, p.parseExpr().nodes...)
	}
	p.eat(")")
	return nodes
}

func (p *parser) parseFor() []*parse.Node {
	p.next() // for
	p.eat("await")
	var nodes []*parse.Node
	if !p.eat("(") {
		return nodes
	}
	p.noIn++
	switch {
	case p.at(";"):
		// empty init
	case p.at("const") || p.at("var") || (p.at("let") && isBindingStart(p.lookahead(1))):
		nodes = append(nodes, p.parseVariableDecl(false, true)...)
	default:
		nodes = append(nodes, p.parseExpr().nodes...)
		for p.eat(",") {
			nodes = append(nodes, p.parseExpr().nodes...)
		}
	}
	p.noIn--
	if p.eat("in") || p.eat("of") {
		nodes = append(nodes, p.parseExpr().nodes...)
		p.eat(")")
		return append(nodes, p.parseStatement()...)
	}
	p.eat(";")
	if !p.at(";") && !p.at(")") {
		nodes = append(nodes, p.parseExpr().nodes...)
	}
	p.eat(";")
	if !p.at(")") {
		nodes = append(nodes, p.parseExpr().nodes...)
		for p.eat(",") {
			nodes = append(nodes, p.parseExpr().nodes...)
		}
	}
	p.eat(")")
	return append(nodes, p.parseStatement()...)
}

func isBindingStart(text string) bool {
	return text == "{" || text == "[" || text == "..." || isNameText(text)
}

// isNameText reports whether text could be an identifier (used for
// lookahead decisions where the token kind is not at hand).
func isNameText(text string) bool {
	if text == "" {
		return false
	}
	for i, r := range text {
		if r == '_' || r == '$' || r == '#' && i == 0 {
			continue
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= 0x80 {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

// parseDecorators parses one or more @expr decorators and returns
// the nodes they contain (usually a call).
func (p *parser) parseDecorators() []*parse.Node {
	var nodes []*parse.Node
	for p.eat("@") {
		// Decorator expression: member chain with optional call and
		// type arguments, e.g. @Injectable(), @ns.Decorator.
		e := p.parsePostfix(p.parsePrimary())
		nodes = append(nodes, e.nodes...)
	}
	return nodes
}

// attachDecorators puts decorator nodes under the first declaration
// node, or leaves them as siblings when there is none.
func attachDecorators(decorators, nodes []*parse.Node) {
	if len(decorators) == 0 || len(nodes) == 0 {
		return
	}
	for _, n := range nodes {
		switch n.Kind {
		case "function", "class", "method", "variable", "interface", "type_alias", "enum":
			n.Children = append(decorators, n.Children...)
			return
		}
	}
}

// --- declarations -------------------------------------------------

// parseDeclaration parses a declaration if one starts here. The
// second result reports whether it did.
func (p *parser) parseDeclaration(exported bool) ([]*parse.Node, bool) {
	switch {
	case p.at("function"):
		return []*parse.Node{p.parseFunction(exported)}, true
	case p.at("async") && p.lookahead(1) == "function":
		return []*parse.Node{p.parseFunction(exported)}, true
	case p.at("class"):
		return []*parse.Node{p.parseClass(exported)}, true
	case p.at("abstract") && p.lookahead(1) == "class":
		p.next() // abstract
		n := p.parseClass(exported)
		n.Attrs["abstract"] = "true"
		return []*parse.Node{n}, true
	case p.at("interface") && isNameText(p.lookahead(1)):
		return []*parse.Node{p.parseInterface(exported)}, true
	case p.at("type") && isNameText(p.lookahead(1)) &&
		(p.lookahead(2) == "=" || p.lookahead(2) == "<"):
		return []*parse.Node{p.parseTypeAlias(exported)}, true
	case p.at("enum") && isNameText(p.lookahead(1)):
		return []*parse.Node{p.parseEnum(exported)}, true
	case p.at("const") && p.lookahead(1) == "enum":
		p.next() // const
		return []*parse.Node{p.parseEnum(exported)}, true
	case p.at("const") || p.at("var"):
		return p.parseVariableDecl(exported, false), true
	case p.at("let") && isBindingStart(p.lookahead(1)):
		return p.parseVariableDecl(exported, false), true
	case p.at("namespace") && (isNameText(p.lookahead(1)) || p.lookahead(1) == "."):
		p.skipNamespace()
		return nil, true
	case p.at("module") && (isNameText(p.lookahead(1)) || strings.HasPrefix(p.lookahead(1), "'") || strings.HasPrefix(p.lookahead(1), "\"")):
		p.skipNamespace()
		return nil, true
	case p.at("declare"):
		return p.parseDeclare(exported), true
	}
	return nil, false
}

// parseDeclare handles `declare ...`: declarations are parsed as
// usual (marked declare="true"); module/global blocks are skipped.
func (p *parser) parseDeclare(exported bool) []*parse.Node {
	p.next() // declare
	if p.at("module") || p.at("namespace") || p.at("global") {
		p.skipNamespace()
		return nil
	}
	if p.at("{") {
		p.skipBalanced("{", "}")
		return nil
	}
	nodes, handled := p.parseDeclaration(exported)
	if !handled {
		// e.g. declare const in a form we missed: resynchronise.
		err := p.errorNode(p.peek(), "unrecognised declare")
		p.synchronize()
		return []*parse.Node{err}
	}
	for _, n := range nodes {
		n.Attrs["declare"] = "true"
	}
	return nodes
}

// skipNamespace skips `namespace A.B { ... }`, `module 'x' { ... }`
// and `global { ... }` without producing nodes.
func (p *parser) skipNamespace() {
	p.next() // namespace / module / global
	for p.atIdentLike() || p.peek().Kind == parse.TokString {
		p.next()
		if !p.eat(".") {
			break
		}
	}
	if p.at("{") {
		p.skipBalanced("{", "}")
	}
	p.eatSemi()
}

func (p *parser) parseImport() *parse.Node {
	start := p.next() // import
	n := mkNode("import", "", start)
	n.Attrs["source"] = ""
	n.Attrs["names"] = ""
	n.Attrs["default"] = ""
	n.Attrs["namespace"] = ""

	if p.peek().Kind == parse.TokString {
		n.Attrs["source"] = p.next().Value
		n.Name = n.Attrs["source"]
		p.eatSemi()
		return p.finish(n)
	}
	// import type ... (but `import type from 'x'` imports a default
	// binding literally named "type").
	if p.at("type") {
		next := p.lookahead(1)
		if next == "{" || next == "*" || (isNameText(next) && next != "from") {
			n.Attrs["type_only"] = "true"
			p.next()
		}
	}
	if p.atIdentLike() && !p.at("from") {
		n.Attrs["default"] = p.next().Text
		if p.eat("=") {
			// Import-equals: import React = require('react'),
			// or import A = Ns.B (entity name, no source).
			if p.at("require") && p.lookahead(1) == "(" {
				p.next()
				p.next()
				if p.peek().Kind == parse.TokString {
					n.Attrs["source"] = p.next().Value
				}
				p.eat(")")
			} else {
				for p.atIdentLike() {
					p.next()
					if !p.eat(".") {
						break
					}
				}
			}
			n.Name = n.Attrs["source"]
			p.eatSemi()
			return p.finish(n)
		}
		p.eat(",")
	}
	if p.eat("*") {
		p.eat("as")
		if p.atIdentLike() {
			n.Attrs["namespace"] = p.next().Text
		}
	} else if p.eat("{") {
		var names []string
		for !p.atEOF() && !p.at("}") {
			if p.eat(",") {
				continue
			}
			// Inline type specifier: import { type Foo, Bar }.
			if p.at("type") && isNameText(p.lookahead(1)) && p.lookahead(1) != "as" {
				p.next()
			}
			if p.peek().Kind == parse.TokString {
				name := p.next().Value
				if p.eat("as") && p.atIdentLike() {
					name += " as " + p.next().Text
				}
				names = append(names, name)
				continue
			}
			if !p.atIdentLike() {
				break
			}
			name := p.next().Text
			if p.eat("as") && p.atIdentLike() {
				name += " as " + p.next().Text
			}
			names = append(names, name)
		}
		p.eat("}")
		n.Attrs["names"] = strings.Join(names, ",")
	}
	if p.eat("from") && p.peek().Kind == parse.TokString {
		n.Attrs["source"] = p.next().Value
	}
	// Import assertions/attributes: assert { type: 'json' }.
	if (p.at("assert") || p.at("with")) && p.lookahead(1) == "{" {
		p.next()
		p.skipBalanced("{", "}")
	}
	n.Name = n.Attrs["source"]
	p.eatSemi()
	return p.finish(n)
}

func (p *parser) parseExport() []*parse.Node {
	start := p.next() // export
	mkExport := func(name, source string) *parse.Node {
		n := mkNode("export", name, start)
		n.Attrs["source"] = source
		return p.finish(n)
	}

	if p.eat("default") {
		decorators := p.parseDecorators()
		if nodes, handled := p.parseDeclaration(true); handled {
			// Anonymous default class/function gets Name "default".
			for _, d := range nodes {
				if d.Name == "" {
					d.Name = "default"
				}
			}
			attachDecorators(decorators, nodes)
			exp := mkExport("default", "")
			if len(nodes) > 0 {
				exp.Attrs["local"] = nodes[0].Name
			}
			return append([]*parse.Node{exp}, nodes...)
		}
		e := p.parseAssignment()
		if e.root != nil && (e.root.Kind == "arrow_function" || e.root.Kind == "function" || e.root.Kind == "class") {
			if e.root.Name == "" {
				e.root.Name = "default"
			}
			e.root.Attrs["exported"] = "true"
		}
		p.eatSemi()
		exp := mkExport("default", "")
		if e.kind == "ident" {
			exp.Attrs["local"] = e.name
		}
		return append([]*parse.Node{exp}, e.nodes...)
	}

	if p.at("as") && p.lookahead(1) == "namespace" {
		p.next()
		p.next()
		name := ""
		if p.atIdentLike() {
			name = p.next().Text
		}
		p.eatSemi()
		exp := mkExport(name, "")
		exp.Attrs["umd"] = "true"
		return []*parse.Node{exp}
	}

	// export type { X } from './x' / export type * from './x'
	typeOnly := false
	if p.at("type") && (p.lookahead(1) == "{" || p.lookahead(1) == "*") {
		p.next()
		typeOnly = true
	}

	if p.at("{") {
		p.next()
		type spec struct{ local, exported string }
		var specs []spec
		for !p.atEOF() && !p.at("}") {
			if p.eat(",") {
				continue
			}
			if p.at("type") && isNameText(p.lookahead(1)) && p.lookahead(1) != "as" {
				p.next()
			}
			if p.peek().Kind == parse.TokString {
				local := p.next().Value
				exported := local
				if p.eat("as") {
					if p.peek().Kind == parse.TokString {
						exported = p.next().Value
					} else if p.atIdentLike() {
						exported = p.next().Text
					}
				}
				specs = append(specs, spec{local, exported})
				continue
			}
			if !p.atIdentLike() {
				break
			}
			local := p.next().Text
			exported := local
			if p.eat("as") && p.atIdentLike() {
				exported = p.next().Text
			}
			specs = append(specs, spec{local, exported})
		}
		p.eat("}")
		source := ""
		if p.eat("from") && p.peek().Kind == parse.TokString {
			source = p.next().Value
		}
		p.eatSemi()
		if len(specs) == 0 {
			return []*parse.Node{mkExport("", source)}
		}
		var out []*parse.Node
		for _, s := range specs {
			exp := mkExport(s.exported, source)
			exp.Attrs["local"] = s.local
			if typeOnly {
				exp.Attrs["type_only"] = "true"
			}
			out = append(out, exp)
		}
		return out
	}

	if p.eat("*") {
		name := "*"
		if p.eat("as") && p.atIdentLike() {
			name = p.next().Text
		}
		source := ""
		if p.eat("from") && p.peek().Kind == parse.TokString {
			source = p.next().Value
		}
		p.eatSemi()
		exp := mkExport(name, source)
		if typeOnly {
			exp.Attrs["type_only"] = "true"
		}
		return []*parse.Node{exp}
	}

	if p.eat("=") {
		// export = identifier (CommonJS-style).
		name := ""
		if p.atIdentLike() {
			name = p.next().Text
		}
		p.eatSemi()
		return []*parse.Node{mkExport(name, "")}
	}

	decorators := p.parseDecorators()
	if nodes, handled := p.parseDeclaration(true); handled {
		attachDecorators(decorators, nodes)
		var out []*parse.Node
		for _, d := range nodes {
			if d.Name != "" {
				out = append(out, mkExport(d.Name, ""))
			}
		}
		return append(out, nodes...)
	}

	err := p.errorNode(p.peek(), "unrecognised export")
	p.synchronize()
	return []*parse.Node{err}
}

// parseFunction parses `async? function name? <T>? (params) (: type)?
// body?`. The name may be empty (function expression, anonymous
// default export). Children are parameter-default/decorator nodes
// followed by body statement nodes.
func (p *parser) parseFunction(exported bool) *parse.Node {
	start := p.peek()
	async := p.eat("async")
	p.eat("function")
	generator := p.eat("*")
	name := ""
	if p.atIdentLike() {
		name = p.next().Text
	}
	n := mkNode("function", name, start)
	if exported {
		n.Attrs["exported"] = "true"
	}
	if async {
		n.Attrs["async"] = "true"
	}
	if generator {
		n.Attrs["generator"] = "true"
	}
	if p.at("<") {
		p.parseTypeParams()
	}
	n.Children = append(n.Children, p.parseParams()...)
	if p.eat(":") {
		p.skipType()
	}
	switch {
	case p.at("{"):
		n.Children = append(n.Children, p.parseBlock()...)
	case p.eat(";"):
		// Overload signature or declare: no body.
	default:
		if !p.atEOF() && !p.at("}") {
			n.Children = append(n.Children, p.errorNode(p.peek(), "expected function body"))
			p.synchronize()
		}
	}
	return p.finish(n)
}

func (p *parser) parseInterface(exported bool) *parse.Node {
	start := p.next() // interface
	name := ""
	if p.atIdentLike() {
		name = p.next().Text
	}
	n := mkNode("interface", name, start)
	if exported {
		n.Attrs["exported"] = "true"
	}
	if p.at("<") {
		p.parseTypeParams()
	}
	if p.eat("extends") {
		for {
			p.skipType()
			if !p.eat(",") {
				break
			}
		}
	}
	if p.at("{") {
		p.skipBalanced("{", "}")
	}
	return p.finish(n)
}

func (p *parser) parseTypeAlias(exported bool) *parse.Node {
	start := p.next() // type
	name := ""
	if p.atIdentLike() {
		name = p.next().Text
	}
	n := mkNode("type_alias", name, start)
	if exported {
		n.Attrs["exported"] = "true"
	}
	if p.at("<") {
		p.parseTypeParams()
	}
	if p.eat("=") {
		p.skipType()
	}
	p.eatSemi()
	return p.finish(n)
}

func (p *parser) parseEnum(exported bool) *parse.Node {
	start := p.next() // enum
	name := ""
	if p.atIdentLike() {
		name = p.next().Text
	}
	n := mkNode("enum", name, start)
	if exported {
		n.Attrs["exported"] = "true"
	}
	if p.eat("{") {
		for !p.atEOF() && !p.at("}") {
			if p.eat(",") || p.eat(";") {
				continue
			}
			before := p.count
			if p.atIdentLike() || p.peek().Kind == parse.TokString {
				p.next() // member name
				if p.eat("=") {
					n.Children = append(n.Children, p.parseAssignment().nodes...)
				}
			}
			if p.count == before {
				p.next()
			}
		}
		p.eat("}")
	}
	return p.finish(n)
}

// parseVariableDecl parses const/let/var declarations. In forMode it
// stops before 'in'/'of' and does not eat a trailing ';'.
func (p *parser) parseVariableDecl(exported, forMode bool) []*parse.Node {
	kw := p.next() // const / let / var
	var out []*parse.Node
	for {
		start := p.peek()
		names, bindNodes := p.parseBindingTarget()
		if len(names) == 0 && len(bindNodes) == 0 {
			err := p.errorNode(p.peek(), "expected variable name")
			out = append(out, err)
			if !forMode {
				p.synchronize()
			}
			return out
		}
		if p.eat(":") {
			p.skipType()
		}
		var initNodes []*parse.Node
		if p.eat("=") {
			e := p.parseAssignment()
			initNodes = e.nodes
			// Name an anonymous arrow/function after the variable.
			if e.root != nil && len(names) == 1 && e.root.Name == "" &&
				(e.root.Kind == "arrow_function" || e.root.Kind == "function" || e.root.Kind == "class") {
				e.root.Name = names[0]
			}
		}
		if len(names) == 0 {
			out = append(out, bindNodes...)
			out = append(out, initNodes...)
		} else {
			for i, name := range names {
				v := mkNode("variable", name, start)
				v.Attrs["declaration"] = kw.Text
				if exported {
					v.Attrs["exported"] = "true"
				}
				if i == 0 {
					v.Children = append(v.Children, bindNodes...)
					v.Children = append(v.Children, initNodes...)
				}
				out = append(out, p.finish(v))
			}
		}
		if !p.eat(",") {
			break
		}
	}
	if !forMode {
		p.eatSemi()
	}
	return out
}

// parseBindingTarget parses an identifier or destructuring pattern
// and returns the bound names plus nodes from defaults/computed
// keys inside the pattern.
func (p *parser) parseBindingTarget() ([]string, []*parse.Node) {
	switch {
	case p.atIdentLike():
		return []string{p.next().Text}, nil
	case p.at("{"):
		return p.parseObjectPattern()
	case p.at("["):
		return p.parseArrayPattern()
	}
	return nil, nil
}

func (p *parser) parseObjectPattern() ([]string, []*parse.Node) {
	p.next() // {
	var names []string
	var nodes []*parse.Node
	for !p.atEOF() && !p.at("}") {
		if p.eat(",") {
			continue
		}
		before := p.count
		if p.eat("...") {
			ns, nsNodes := p.parseBindingTarget()
			names = append(names, ns...)
			nodes = append(nodes, nsNodes...)
		} else if p.eat("[") {
			nodes = append(nodes, p.parseExpr().nodes...)
			p.eat("]")
			if p.eat(":") {
				ns, nsNodes := p.parseBindingTarget()
				names = append(names, ns...)
				nodes = append(nodes, nsNodes...)
			}
		} else if p.atIdentLike() || p.peek().Kind == parse.TokString || p.peek().Kind == parse.TokNumber {
			key := p.next()
			keyName := key.Text
			if key.Kind == parse.TokString {
				keyName = key.Value
			}
			if p.eat(":") {
				ns, nsNodes := p.parseBindingTarget()
				names = append(names, ns...)
				nodes = append(nodes, nsNodes...)
			} else if key.Kind != parse.TokNumber {
				names = append(names, keyName)
			}
		}
		if p.eat("=") {
			nodes = append(nodes, p.parseAssignment().nodes...)
		}
		if p.count == before {
			break // broken pattern: let the caller resynchronise
		}
	}
	p.eat("}")
	return names, nodes
}

func (p *parser) parseArrayPattern() ([]string, []*parse.Node) {
	p.next() // [
	var names []string
	var nodes []*parse.Node
	for !p.atEOF() && !p.at("]") {
		if p.eat(",") {
			continue
		}
		before := p.count
		p.eat("...")
		ns, nsNodes := p.parseBindingTarget()
		names = append(names, ns...)
		nodes = append(nodes, nsNodes...)
		if p.eat("=") {
			nodes = append(nodes, p.parseAssignment().nodes...)
		}
		if p.count == before {
			break
		}
	}
	p.eat("]")
	return names, nodes
}

// parseClass parses `class Name? <T>? extends expr? implements
// types? { members }`, as declaration or expression.
func (p *parser) parseClass(exported bool) *parse.Node {
	start := p.next() // class
	name := ""
	if p.atIdentLike() && !p.at("extends") && !p.at("implements") {
		name = p.next().Text
	}
	n := mkNode("class", name, start)
	if exported {
		n.Attrs["exported"] = "true"
	}
	if p.at("<") {
		p.parseTypeParams()
	}
	if p.eat("extends") {
		n.Children = append(n.Children, p.parseHeritage().nodes...)
	}
	if p.eat("implements") {
		for {
			p.skipType()
			if !p.eat(",") {
				break
			}
		}
	}
	if p.eat("{") {
		n.Children = append(n.Children, p.parseClassBody()...)
		p.eat("}")
	} else if !p.atEOF() {
		n.Children = append(n.Children, p.errorNode(p.peek(), "expected class body"))
		p.synchronize()
	}
	return p.finish(n)
}

// parseHeritage parses a class extends expression, allowing type
// arguments (`extends Base<T>`) before the body brace.
func (p *parser) parseHeritage() exprInfo {
	e := p.parsePostfix(p.parsePrimary())
	for p.at("<") {
		s := p.snap()
		if !p.trySkipTypeArgs() {
			p.restore(s)
			break
		}
		// Type arguments consumed; a call/member may still follow
		// (extends mixin(Base)<T> is not valid, but be tolerant).
		e = p.parsePostfix(e)
	}
	return e
}

var memberModifiers = map[string]bool{
	"public": true, "private": true, "protected": true,
	"static": true, "readonly": true, "abstract": true,
	"async": true, "declare": true, "override": true, "accessor": true,
}

// parseClassBody parses class members up to (not including) '}'.
func (p *parser) parseClassBody() []*parse.Node {
	var out []*parse.Node
	for !p.atEOF() && !p.at("}") {
		if p.eat(";") {
			continue
		}
		before := p.count
		out = append(out, p.parseClassMember()...)
		if p.count == before {
			out = append(out, p.errorNode(p.peek(), "unrecognised class member"))
			p.next()
		}
	}
	return out
}

func (p *parser) parseClassMember() []*parse.Node {
	start := p.peek()
	decorators := p.parseDecorators()

	mods := map[string]bool{}
	for p.atIdentLike() && memberModifiers[p.peek().Text] {
		// A modifier word followed by '(' ':' '=' ';' '?' '!' is
		// the member name itself (static() {}, async = 1, ...),
		// except `static { }` which is a static block.
		next := p.lookahead(1)
		if p.at("static") && next == "{" {
			p.next()
			return p.parseBlock()
		}
		if next == "(" || next == ":" || next == "=" || next == ";" || next == "?" || next == "!" || next == "<" {
			break
		}
		mods[p.next().Text] = true
		// Decorators may also appear after modifiers in the wild.
		decorators = append(decorators, p.parseDecorators()...)
	}

	// Index signature: [key: string]: T
	if p.at("[") {
		s := p.snap()
		p.next()
		isIndex := p.atIdentLike() && p.lookahead(1) == ":"
		p.restore(s)
		if isIndex {
			p.skipBalanced("[", "]")
			if p.eat(":") {
				p.skipType()
			}
			p.eatSemi()
			return nil
		}
	}

	// Getter/setter: get name() {} — method named "get"/"set" with
	// the property in Attrs["property"]. `get() {}` is a plain
	// method named get.
	accessor := ""
	if (p.at("get") || p.at("set")) && p.lookahead(1) != "(" && p.lookahead(1) != ":" &&
		p.lookahead(1) != "=" && p.lookahead(1) != ";" && p.lookahead(1) != "?" {
		accessor = p.next().Text
	}

	generator := p.eat("*")

	// Member name: identifier, #private, string, number, computed.
	name := ""
	var nameNodes []*parse.Node
	switch {
	case p.at("["):
		p.next()
		nameNodes = p.parseExpr().nodes
		p.eat("]")
	case p.atIdentLike():
		name = p.next().Text
	case p.peek().Kind == parse.TokString:
		name = p.next().Value
	case p.peek().Kind == parse.TokNumber:
		name = p.next().Text
	default:
		err := p.errorNode(p.peek(), "unrecognised class member")
		p.synchronize()
		return []*parse.Node{err}
	}
	p.eat("?") // optional member
	p.eat("!") // definite assignment
	if p.at("<") {
		p.parseTypeParams()
	}

	if p.at("(") {
		m := mkNode("method", name, start)
		if accessor != "" {
			m.Name = accessor
			m.Attrs["property"] = name
			m.Attrs["accessor"] = accessor
		}
		if mods["static"] {
			m.Attrs["static"] = "true"
		}
		if mods["async"] {
			m.Attrs["async"] = "true"
		}
		if generator {
			m.Attrs["generator"] = "true"
		}
		m.Children = append(m.Children, decorators...)
		m.Children = append(m.Children, nameNodes...)
		m.Children = append(m.Children, p.parseParams()...)
		if p.eat(":") {
			p.skipType()
		}
		switch {
		case p.at("{"):
			m.Children = append(m.Children, p.parseBlock()...)
		case p.eat(";"):
			// Overload/abstract signature.
		default:
			if !p.atEOF() && !p.at("}") {
				m.Children = append(m.Children, p.errorNode(p.peek(), "expected method body"))
				p.synchronize()
			}
		}
		return []*parse.Node{p.finish(m)}
	}

	// Field: name (: type)? (= initializer)? ;
	if p.eat(":") {
		p.skipType()
	}
	var initNodes []*parse.Node
	var initRoot *parse.Node
	if p.eat("=") {
		e := p.parseAssignment()
		initNodes = e.nodes
		initRoot = e.root
	}
	p.eatSemi()
	if initRoot != nil && (initRoot.Kind == "arrow_function" || initRoot.Kind == "function") {
		// Arrow-valued field behaves as a method.
		m := mkNode("method", name, start)
		if mods["static"] {
			m.Attrs["static"] = "true"
		}
		if initRoot.Name == "" {
			initRoot.Name = name
		}
		m.Children = append(m.Children, decorators...)
		m.Children = append(m.Children, nameNodes...)
		m.Children = append(m.Children, initNodes...)
		return []*parse.Node{p.finish(m)}
	}
	// Plain field: initializer calls sit directly under the class.
	return append(append(decorators, nameNodes...), initNodes...)
}
