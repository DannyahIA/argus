package typescript

import (
	"strings"

	"github.com/DannyahIA/argus/internal/parse"
)

// exprInfo is what the Pratt expression parser returns: the nodes
// the expression produced (calls, arrow/function/class nodes, in
// document order, nested where the grammar nests them) plus enough
// shape to name a call when this expression is the callee.
type exprInfo struct {
	nodes    []*parse.Node
	root     *parse.Node // set when the expression is one arrow/function/class/call node
	name     string      // identifier name, or member property name
	receiver string      // dotted receiver for member expressions
	kind     string      // "ident", "member" or "" (anything else)
	start    parse.Token // first token of the expression (call position)
}

func (e *exprInfo) absorb(other exprInfo) {
	e.nodes = append(e.nodes, other.nodes...)
}

// Binary operator precedences for the Pratt parser. Assignment,
// ternary and arrow are handled above this table.
var binPrec = map[string]int{
	"??": 1, "||": 2, "&&": 3,
	"|": 4, "^": 5, "&": 6,
	"==": 7, "!=": 7, "===": 7, "!==": 7,
	"<": 8, ">": 8, "<=": 8, ">=": 8, "instanceof": 8, "in": 8,
	"<<": 9, ">>": 9, ">>>": 9,
	"+": 10, "-": 10,
	"*": 11, "/": 11, "%": 11,
	"**": 12,
}

var assignOps = map[string]bool{
	"=": true, "+=": true, "-=": true, "*=": true, "/=": true,
	"%=": true, "**=": true, "<<=": true, ">>=": true, ">>>=": true,
	"&=": true, "|=": true, "^=": true, "&&=": true, "||=": true,
	"??=": true,
}

// parseExpr parses a full expression (assignment level; commas are
// the caller's business).
func (p *parser) parseExpr() exprInfo { return p.parseAssignment() }

func (p *parser) parseAssignment() exprInfo {
	if p.depth > maxDepth {
		n := p.errorNode(p.peek(), "nesting too deep")
		p.next()
		return exprInfo{nodes: []*parse.Node{n}}
	}
	p.depth++
	defer func() { p.depth-- }()

	if arrow, ok := p.tryParseArrow(); ok {
		return arrow
	}
	left := p.parseConditional()
	if assignOps[p.peek().Text] && p.peek().Kind == parse.TokPunct {
		p.next()
		right := p.parseAssignment()
		left.absorb(right)
		left.kind, left.name, left.receiver, left.root = "", "", "", nil
	}
	return left
}

// tryParseArrow speculatively parses an arrow function:
//
//	x => body | async x => body | (params) (: type)? => body
//	async (params) => body | <T>(params) => body
//
// On failure the lexer state is restored and ok is false.
func (p *parser) tryParseArrow() (exprInfo, bool) {
	start := p.peek()

	// Single-parameter forms: x => ..., async x => ...
	if p.peek().Kind == parse.TokIdent && p.lookahead(1) == "=>" && !p.at("async") {
		p.next() // parameter
		p.next() // =>
		return p.finishArrow(start, nil, false), true
	}
	if p.at("async") && p.lookahead(2) == "=>" && isNameText(p.lookahead(1)) {
		p.next() // async
		p.next() // parameter
		p.next() // =>
		return p.finishArrow(start, nil, true), true
	}

	// Parenthesised / generic forms need speculation: '(' may open
	// a parenthesised expression and '<' a JSX element/comparison.
	if !p.at("(") && !p.at("<") && !(p.at("async") && p.lookahead(1) == "(") {
		return exprInfo{}, false
	}
	s := p.snap()
	async := p.eat("async")
	if p.at("<") {
		if !p.tryParseTypeParams() {
			p.restore(s)
			return exprInfo{}, false
		}
	}
	if !p.at("(") {
		p.restore(s)
		return exprInfo{}, false
	}
	paramNodes, ok := p.tryParseParams()
	if !ok {
		p.restore(s)
		return exprInfo{}, false
	}
	if p.eat(":") {
		p.skipType()
	}
	if !p.eat("=>") {
		p.restore(s)
		return exprInfo{}, false
	}
	return p.finishArrow(start, paramNodes, async), true
}

func (p *parser) finishArrow(start parse.Token, paramNodes []*parse.Node, async bool) exprInfo {
	n := mkNode("arrow_function", "", start)
	if async {
		n.Attrs["async"] = "true"
	}
	n.Children = append(n.Children, paramNodes...)
	if p.at("{") {
		n.Children = append(n.Children, p.parseBlock()...)
	} else {
		n.Children = append(n.Children, p.parseAssignment().nodes...)
	}
	p.finish(n)
	return exprInfo{nodes: []*parse.Node{n}, root: n, start: start}
}

func (p *parser) parseConditional() exprInfo {
	left := p.parseBinary(0)
	if p.at("?") {
		p.next()
		then := p.parseAssignment()
		p.eat(":")
		els := p.parseAssignment()
		left.absorb(then)
		left.absorb(els)
		left.kind, left.name, left.receiver, left.root = "", "", "", nil
	}
	return left
}

func (p *parser) parseBinary(minPrec int) exprInfo {
	left := p.parseUnary()
	for {
		// Type assertions bind like postfix: expr as Type,
		// expr satisfies Type.
		if p.at("as") || p.at("satisfies") {
			p.next()
			p.skipType()
			left.kind, left.name, left.receiver = "", "", ""
			continue
		}
		t := p.peek()
		op := t.Text
		if t.Kind != parse.TokPunct && op != "instanceof" && op != "in" {
			break
		}
		if op == "in" && p.noIn > 0 {
			break
		}
		prec, ok := binPrec[op]
		if !ok || prec < minPrec {
			break
		}
		p.next()
		// '**' is right-associative; the rest are left-associative.
		nextMin := prec + 1
		if op == "**" {
			nextMin = prec
		}
		right := p.parseBinary(nextMin)
		left.absorb(right)
		left.kind, left.name, left.receiver, left.root = "", "", "", nil
	}
	return left
}

func (p *parser) parseUnary() exprInfo {
	t := p.peek()
	switch {
	case p.at("!"), p.at("~"), p.at("+"), p.at("-"), p.at("++"), p.at("--"),
		p.at("typeof"), p.at("void"), p.at("delete"), p.at("await"):
		p.next()
		e := p.parseUnary()
		e.kind, e.name, e.receiver, e.root = "", "", "", nil
		e.start = t
		return e
	case p.at("yield"):
		p.next()
		p.eat("*")
		// yield with no operand: next token starts a new statement
		// or closes the enclosing construct.
		if p.at(";") || p.at(")") || p.at("]") || p.at("}") || p.at(",") || p.at(":") || p.atEOF() {
			return exprInfo{}
		}
		e := p.parseAssignment()
		e.kind, e.name, e.receiver, e.root = "", "", "", nil
		return e
	case p.at("new"):
		return p.parseNew()
	}
	return p.parsePostfix(p.parsePrimary())
}

// parseNew parses `new Callee<T>? (args)?` as a call node with
// Attrs["new"]="true", then any postfix chain on the result.
func (p *parser) parseNew() exprInfo {
	start := p.next() // new
	if p.eat(".") {
		// new.target
		if p.atIdentLike() {
			p.next()
		}
		return exprInfo{}
	}
	callee := p.parsePrimary()
	// Member chain without calls: new ns.Foo.Bar(...)
	for p.at(".") || p.at("?.") {
		p.next()
		if p.atIdentLike() {
			prop := p.next().Text
			callee.receiver = joinReceiver(callee)
			callee.name = prop
			callee.kind = "member"
		}
	}
	if p.at("<") {
		s := p.snap()
		if !p.trySkipTypeArgs() {
			p.restore(s)
		}
	}
	var argNodes []*parse.Node
	if p.at("(") {
		argNodes = p.parseArgs()
	}
	call := mkNode("call", callee.name, start)
	call.Attrs["new"] = "true"
	if callee.receiver != "" {
		call.Attrs["receiver"] = callee.receiver
	}
	call.Children = append(call.Children, argNodes...)
	p.finish(call)
	// Callee nodes stay siblings before the call so Query order is
	// document order even for chains: builder().step().finish()
	// yields builder, step, finish.
	nodes := append(append([]*parse.Node{}, callee.nodes...), call)
	return p.parsePostfix(exprInfo{nodes: nodes, root: call, start: start})
}

func joinReceiver(e exprInfo) string {
	if e.kind == "ident" {
		return e.name
	}
	if e.kind == "member" {
		if e.receiver != "" {
			return e.receiver + "." + e.name
		}
		return e.name
	}
	return ""
}

// parsePostfix applies member access, calls, tagged templates,
// optional chaining, index access and non-null assertions.
func (p *parser) parsePostfix(e exprInfo) exprInfo {
	for {
		switch {
		case p.at(".") || (p.at("?.") && p.lookahead(1) != "(" && p.lookahead(1) != "["):
			p.next()
			if p.atIdentLike() {
				prop := p.next().Text
				e.receiver = joinReceiver(e)
				e.name = prop
				e.kind = "member"
				e.root = nil
			} else {
				e.kind, e.name, e.receiver = "", "", ""
			}
		case p.at("[") || (p.at("?.") && p.lookahead(1) == "["):
			p.next() // [ or ?.
			if p.at("[") {
				p.next()
			}
			// obj['method'] keeps the name for a following call.
			if p.peek().Kind == parse.TokString && p.lookahead(1) == "]" {
				prop := p.next().Value
				p.next() // ]
				e.receiver = joinReceiver(e)
				e.name = prop
				e.kind = "member"
				e.root = nil
			} else {
				inner := p.parseExpr()
				for p.eat(",") {
					inner.absorb(p.parseExpr())
				}
				p.eat("]")
				e.absorb(inner)
				e.kind, e.name, e.receiver, e.root = "", "", "", nil
			}
		case p.at("(") || (p.at("?.") && p.lookahead(1) == "("):
			start := e.start
			if start.Line == 0 {
				start = p.peek()
			}
			if p.at("?.") {
				p.next()
			}
			args := p.parseArgs()
			call := mkNode("call", e.name, start)
			if e.receiver != "" {
				call.Attrs["receiver"] = e.receiver
			}
			// Argument calls are children; callee calls stay
			// siblings before this call (document order for
			// chains, as in parseNew).
			call.Children = append(call.Children, args...)
			p.finish(call)
			nodes := append(append([]*parse.Node{}, e.nodes...), call)
			e = exprInfo{nodes: nodes, root: call, start: start}
		case p.peek().Kind == parse.TokTemplate:
			// Tagged template: tag`...` is a call.
			start := e.start
			if start.Line == 0 {
				start = p.peek()
			}
			tmpl := p.next()
			call := mkNode("call", e.name, start)
			if e.receiver != "" {
				call.Attrs["receiver"] = e.receiver
			}
			call.Children = append(call.Children, p.templateNodes(tmpl)...)
			p.finish(call)
			nodes := append(append([]*parse.Node{}, e.nodes...), call)
			e = exprInfo{nodes: nodes, root: call, start: start}
		case p.at("<"):
			// Generic call: f<T>(args). Speculative: '<' is far
			// more often a comparison.
			s := p.snap()
			if p.trySkipTypeArgs() && (p.at("(") || p.peek().Kind == parse.TokTemplate) {
				continue
			}
			p.restore(s)
			return e
		case p.at("++") || p.at("--"):
			// Postfix only on the same line (ASI).
			if p.peek().Line != p.last.Line {
				return e
			}
			p.next()
			e.kind, e.name, e.receiver, e.root = "", "", "", nil
		case p.at("!"):
			// Non-null assertion: expr! (but not expr != ...,
			// which lexes as one token). Only when what follows
			// can continue the expression.
			next := p.lookahead(1)
			if next == "." || next == "?." || next == "(" || next == "[" || next == ";" ||
				next == "," || next == ")" || next == "]" || next == "}" || next == ":" {
				p.next()
				continue
			}
			return e
		default:
			return e
		}
	}
}

// parseArgs parses '(' arguments ')' and returns their nodes.
func (p *parser) parseArgs() []*parse.Node {
	p.eat("(")
	var nodes []*parse.Node
	for !p.atEOF() && !p.at(")") {
		if p.eat(",") {
			continue
		}
		before := p.count
		p.eat("...")
		nodes = append(nodes, p.parseAssignment().nodes...)
		if p.count == before {
			p.next()
		}
	}
	p.eat(")")
	return nodes
}

// parsePrimary parses literals, identifiers, grouping, array/object
// literals, function/class expressions, JSX and templates.
func (p *parser) parsePrimary() exprInfo {
	t := p.peek()
	switch {
	case t.Kind == parse.TokNumber || t.Kind == parse.TokRegex:
		p.next()
		return exprInfo{start: t}
	case t.Kind == parse.TokString:
		p.next()
		return exprInfo{start: t}
	case t.Kind == parse.TokTemplate:
		p.next()
		return exprInfo{nodes: p.templateNodes(t), start: t}
	case p.at("function") || (p.at("async") && p.lookahead(1) == "function"):
		n := p.parseFunction(false)
		return exprInfo{nodes: []*parse.Node{n}, root: n, start: t}
	case p.at("class"):
		n := p.parseClass(false)
		return exprInfo{nodes: []*parse.Node{n}, root: n, start: t}
	case p.at("import"):
		start := p.next()
		if p.eat(".") {
			// import.meta
			if p.atIdentLike() {
				p.next()
			}
			return exprInfo{kind: "member", name: "meta", receiver: "import", start: t}
		}
		if p.at("(") {
			// Dynamic import: a call named "import"; capture the
			// specifier when it is a plain string.
			s := p.snap()
			p.next() // (
			source := ""
			if p.peek().Kind == parse.TokString {
				source = p.peek().Value
			}
			p.restore(s)
			args := p.parseArgs()
			call := mkNode("call", "import", start)
			if source != "" {
				call.Attrs["source"] = source
			}
			call.Children = append(call.Children, args...)
			p.finish(call)
			return exprInfo{nodes: []*parse.Node{call}, root: call, start: t}
		}
		return exprInfo{kind: "ident", name: "import", start: t}
	case p.at("("):
		p.next()
		e := p.parseExpr()
		for p.eat(",") {
			e.absorb(p.parseAssignment())
		}
		p.eat(")")
		e.kind, e.name, e.receiver, e.root = "", "", "", nil
		e.start = t
		return e
	case p.at("["):
		e := p.parseArrayLiteral()
		e.start = t
		return e
	case p.at("{"):
		e := p.parseObjectLiteral()
		e.start = t
		return e
	case p.at("<"):
		if p.tsx {
			if nodes, ok := p.tryParseJSX(); ok {
				return exprInfo{nodes: nodes}
			}
		} else {
			// Type assertion <Type>expr (not valid in TSX).
			s := p.snap()
			p.next() // <
			p.skipType()
			if p.eatAngleClose() {
				e := p.parseUnary()
				e.kind, e.name, e.receiver, e.root = "", "", "", nil
				return e
			}
			p.restore(s)
		}
		err := p.errorNode(t, "unexpected <")
		p.next()
		return exprInfo{nodes: []*parse.Node{err}, start: t}
	case t.Kind == parse.TokIdent || t.Kind == parse.TokKeyword:
		// Contextual keywords that cannot start an operand are
		// errors here; everything else is an identifier.
		switch t.Text {
		case "else", "catch", "finally", "case", "default", "extends",
			"instanceof", "in", "return", "throw", "break", "continue",
			"if", "for", "while", "do", "switch", "try", "with",
			"var", "let", "const", "enum", "export":
			err := p.errorNode(t, "unexpected "+t.Text)
			p.next()
			return exprInfo{nodes: []*parse.Node{err}, start: t}
		}
		p.next()
		return exprInfo{kind: "ident", name: t.Text, start: t}
	default:
		err := p.errorNode(t, "unexpected token")
		// Do not consume closers/separators: the caller owns them
		// and the statement-level progress guard prevents spinning.
		switch t.Text {
		case "}", ")", "]", ";", ",", ":", ">":
			if t.Kind == parse.TokEOF {
				return exprInfo{nodes: []*parse.Node{err}, start: t}
			}
			return exprInfo{nodes: []*parse.Node{err}, start: t}
		}
		if t.Kind != parse.TokEOF {
			p.next()
		}
		return exprInfo{nodes: []*parse.Node{err}, start: t}
	}
}

func (p *parser) parseArrayLiteral() exprInfo {
	p.next() // [
	var nodes []*parse.Node
	for !p.atEOF() && !p.at("]") {
		if p.eat(",") {
			continue
		}
		before := p.count
		p.eat("...")
		nodes = append(nodes, p.parseAssignment().nodes...)
		if p.count == before {
			p.next()
		}
	}
	p.eat("]")
	return exprInfo{nodes: nodes}
}

func (p *parser) parseObjectLiteral() exprInfo {
	p.next() // {
	var nodes []*parse.Node
	for !p.atEOF() && !p.at("}") {
		if p.eat(",") || p.eat(";") {
			continue
		}
		before := p.count
		nodes = append(nodes, p.parseObjectMember()...)
		if p.count == before {
			p.next()
		}
	}
	p.eat("}")
	return exprInfo{nodes: nodes}
}

// parseObjectMember parses one object-literal member: spread,
// shorthand, key: value, method shorthand, get/set/async/generator
// methods and computed keys. Methods become "function" nodes.
func (p *parser) parseObjectMember() []*parse.Node {
	start := p.peek()
	if p.eat("...") {
		return p.parseAssignment().nodes
	}
	// async / get / set / * method prefixes, when a name follows.
	accessor := ""
	async := false
	generator := false
	if (p.at("get") || p.at("set") || p.at("async")) &&
		p.lookahead(1) != "(" && p.lookahead(1) != ":" && p.lookahead(1) != "," &&
		p.lookahead(1) != "}" && p.lookahead(1) != "=" {
		if p.at("async") {
			async = true
		} else {
			accessor = p.peek().Text
		}
		p.next()
	}
	if p.eat("*") {
		generator = true
	}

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
		return nameNodes
	}

	if p.at("<") {
		p.parseTypeParams()
	}
	if p.at("(") {
		fn := mkNode("function", name, start)
		if accessor != "" {
			fn.Attrs["accessor"] = accessor
		}
		if async {
			fn.Attrs["async"] = "true"
		}
		if generator {
			fn.Attrs["generator"] = "true"
		}
		fn.Children = append(fn.Children, nameNodes...)
		fn.Children = append(fn.Children, p.parseParams()...)
		if p.eat(":") {
			p.skipType()
		}
		if p.at("{") {
			fn.Children = append(fn.Children, p.parseBlock()...)
		}
		p.finish(fn)
		return []*parse.Node{fn}
	}
	if p.eat(":") {
		e := p.parseAssignment()
		if e.root != nil && e.root.Name == "" &&
			(e.root.Kind == "arrow_function" || e.root.Kind == "function") {
			e.root.Name = name
		}
		return append(nameNodes, e.nodes...)
	}
	if p.eat("=") {
		// Destructuring default in an assignment pattern.
		return append(nameNodes, p.parseAssignment().nodes...)
	}
	// Shorthand property: no nodes.
	return nameNodes
}

// templateNodes extracts the ${...} interpolations of a template
// token and parses each for calls, adjusting positions to the
// template's location.
func (p *parser) templateNodes(tok parse.Token) []*parse.Node {
	raw := tok.Text
	var out []*parse.Node
	i := 0
	for i < len(raw) {
		if raw[i] == '\\' {
			i += 2
			continue
		}
		if raw[i] == '$' && i+1 < len(raw) && raw[i+1] == '{' {
			expr, end := extractInterpolation(raw, i+2)
			if expr != "" {
				sub := &parser{lex: parse.NewLexer(expr, spec), tsx: p.tsx}
				nodes := sub.parseExpr().nodes
				// Position adjustment: lines before the
				// interpolation within the raw template.
				prefix := raw[:i+2]
				lineOff := strings.Count(prefix, "\n")
				colOff := 0
				if lineOff == 0 {
					colOff = tok.Column + len([]rune(prefix))
				}
				for _, n := range nodes {
					shiftNode(n, tok.Line+lineOff, colOff)
				}
				out = append(out, nodes...)
			}
			i = end
			continue
		}
		i++
	}
	return out
}

func shiftNode(n *parse.Node, baseLine, colOff int) {
	origLine := n.Line
	n.Line = baseLine + origLine - 1
	n.EndLine = baseLine + n.EndLine - 1
	if origLine == 1 && colOff > 0 {
		n.Column += colOff - 1
	}
	for _, c := range n.Children {
		shiftNode(c, baseLine, colOff)
	}
}

// extractInterpolation returns the expression text starting at raw[i]
// (just after '${') and the index just past the matching '}'.
func extractInterpolation(raw string, i int) (string, int) {
	start := i
	depth := 1
	for i < len(raw) {
		c := raw[i]
		switch c {
		case '{':
			depth++
			i++
		case '}':
			depth--
			if depth == 0 {
				return raw[start:i], i + 1
			}
			i++
		case '\'', '"':
			i++
			for i < len(raw) && raw[i] != c && raw[i] != '\n' {
				if raw[i] == '\\' {
					i++
				}
				i++
			}
			i++
		case '`':
			i++
			for i < len(raw) && raw[i] != '`' {
				if raw[i] == '\\' {
					i++
				} else if raw[i] == '$' && i+1 < len(raw) && raw[i+1] == '{' {
					_, end := extractInterpolation(raw, i+2)
					i = end
					continue
				}
				i++
			}
			i++
		default:
			i++
		}
	}
	return raw[start:], len(raw)
}

// --- JSX ----------------------------------------------------------

// tryParseJSX parses a JSX element or fragment in TSX mode and
// returns the nodes found inside it (calls in attributes, expression
// containers and children). It is speculative: when the input is not
// JSX (e.g. a comparison or generic arrow already ruled out), it
// restores state and reports false. Generic arrows are tried before
// this by tryParseArrow; a '<' followed by a name or '>' here is JSX.
func (p *parser) tryParseJSX() ([]*parse.Node, bool) {
	next := p.lookahead(1)
	if next != ">" && !isNameText(next) {
		return nil, false
	}
	nodes := p.parseJSXElement()
	return nodes, true
}

// parseJSXElement parses '<' ... with the lexer mode toggles JSX
// needs. On entry the next token is '<'; on exit the lexer is back
// in normal (non-JSX-text) mode.
func (p *parser) parseJSXElement() []*parse.Node {
	var nodes []*parse.Node
	p.next() // <
	if p.eat(">") {
		// Fragment <>...</>
		nodes = append(nodes, p.parseJSXChildren()...)
		return nodes
	}
	p.parseJSXName()
	// Attributes.
	for !p.atEOF() && !p.at(">") && !p.at("/") {
		before := p.count
		if p.eat("{") {
			p.eat("...")
			nodes = append(nodes, p.parseExpr().nodes...)
			p.eat("}")
			continue
		}
		if p.atIdentLike() {
			p.next() // attribute name
			for (p.at("-") || p.at(":")) && isNameText(p.lookahead(1)) {
				p.next()
				p.next()
			}
			if p.eat("=") {
				switch {
				case p.peek().Kind == parse.TokString:
					p.next()
				case p.at("{"):
					p.next()
					nodes = append(nodes, p.parseExpr().nodes...)
					p.eat("}")
				default:
					p.next()
				}
			}
			continue
		}
		if p.count == before {
			p.next()
		}
	}
	if p.eat("/") {
		p.eat(">") // self-closing
		return nodes
	}
	if !p.eat(">") {
		return nodes
	}
	nodes = append(nodes, p.parseJSXChildren()...)
	return nodes
}

func (p *parser) parseJSXName() {
	if p.atIdentLike() {
		p.next()
	}
	for (p.at(".") || p.at("-") || p.at(":")) && isNameText(p.lookahead(1)) {
		p.next()
		p.next()
	}
}

// parseJSXChildren parses children up to and including the closing
// tag. The lexer is switched to JSX-text mode so prose is one token.
func (p *parser) parseJSXChildren() []*parse.Node {
	var nodes []*parse.Node
	for {
		p.lex.JSXText = true
		t := p.peek()
		switch {
		case t.Kind == parse.TokEOF:
			p.lex.JSXText = false
			return nodes
		case t.Kind == parse.TokJSXText:
			p.next()
		case p.at("{"):
			p.lex.JSXText = false
			p.next() // {
			p.eat("...")
			if !p.at("}") {
				nodes = append(nodes, p.parseExpr().nodes...)
				for p.eat(",") {
					nodes = append(nodes, p.parseAssignment().nodes...)
				}
			}
			p.eat("}")
		case p.at("<"):
			p.lex.JSXText = false
			if p.lookahead(1) == "/" {
				// Closing tag </name> or </>.
				p.next() // <
				p.next() // /
				p.parseJSXName()
				p.eat(">")
				return nodes
			}
			nodes = append(nodes, p.parseJSXElement()...)
		default:
			p.lex.JSXText = false
			p.next()
		}
	}
}
