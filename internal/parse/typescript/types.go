package typescript

import "github.com/DannyahIA/argus/internal/parse"

// This file parses and discards TypeScript type syntax: annotations,
// generic parameter/argument lists and parameter lists. Types never
// produce nodes, but they must be consumed exactly so the value-level
// parse stays in sync (union/intersection/tuple/object/function/
// conditional/mapped/template-literal types, Array<string>,
// Map<string, number>, and friends).

// skipBalanced consumes a balanced open...close token run. The next
// token must be open. Strings and templates are single tokens, so
// braces inside them do not count.
func (p *parser) skipBalanced(open, close string) {
	if !p.eat(open) {
		return
	}
	depth := 1
	for depth > 0 && !p.atEOF() {
		t := p.next()
		if t.Kind != parse.TokPunct {
			continue
		}
		if t.Text == open {
			depth++
		} else if t.Text == close {
			depth--
		}
	}
}

// eatAngleClose consumes one '>' closing a generic list, splitting
// a '>>' or '>>>' token when nested generics share one token
// (Array<Array<string>>).
func (p *parser) eatAngleClose() bool {
	t := p.peek()
	if t.Kind != parse.TokPunct || len(t.Text) == 0 || t.Text[0] != '>' {
		return false
	}
	if t.Text == ">" {
		p.next()
		return true
	}
	if t.Text == ">>" || t.Text == ">>>" {
		// Consume one '>' and leave the rest as the next token.
		p.tok.Text = t.Text[1:]
		p.tok.Column++
		p.last = t
		p.count++
		return true
	}
	return false
}

// parseTypeParams parses a declaration's <T extends U = V, ...> list
// tolerantly. The next token must be '<'.
func (p *parser) parseTypeParams() {
	p.next() // <
	for !p.atEOF() {
		if p.eatAngleClose() {
			return
		}
		if p.eat(",") {
			continue
		}
		before := p.count
		for p.at("const") || p.at("in") || p.at("out") {
			p.next()
		}
		if p.atIdentLike() {
			p.next() // parameter name
		}
		if p.eat("extends") {
			p.skipType()
		}
		if p.eat("=") {
			p.skipType()
		}
		if p.count == before {
			p.next()
		}
	}
}

// tryParseTypeParams is the speculative form used for generic arrow
// functions: it restores state and reports false unless a well-formed
// <...> list is present.
func (p *parser) tryParseTypeParams() bool {
	s := p.snap()
	if !p.eat("<") {
		p.restore(s)
		return false
	}
	seen := 0
	for {
		for p.at("const") || p.at("in") || p.at("out") {
			p.next()
		}
		if !p.atIdentLike() {
			p.restore(s)
			return false
		}
		p.next()
		seen++
		if p.eat("extends") {
			p.skipType()
		}
		if p.eat("=") {
			p.skipType()
		}
		if p.eat(",") {
			if p.at(">") || p.peek().Text == ">>" {
				break // trailing comma: <T,> in TSX
			}
			continue
		}
		break
	}
	if seen == 0 || !p.eatAngleClose() {
		p.restore(s)
		return false
	}
	return true
}

// trySkipTypeArgs speculatively skips a generic argument list
// <string, number> in an expression or type. It restores state and
// reports false when the '<' does not open a well-formed list (the
// usual case being a less-than comparison).
func (p *parser) trySkipTypeArgs() bool {
	s := p.snap()
	if !p.eat("<") {
		p.restore(s)
		return false
	}
	for {
		before := p.count
		p.skipType()
		if p.count == before {
			p.restore(s)
			return false
		}
		if p.eat(",") {
			continue
		}
		break
	}
	if !p.eatAngleClose() {
		p.restore(s)
		return false
	}
	return true
}

// skipType consumes one type.
func (p *parser) skipType() { p.parseType() }

// parseType consumes a type, including conditional and function
// types.
func (p *parser) parseType() {
	if p.depth > maxDepth {
		p.next()
		return
	}
	p.depth++
	defer func() { p.depth-- }()

	// Generic function type: <T>(x: T) => T
	if p.at("<") {
		s := p.snap()
		if p.tryParseTypeParams() && p.at("(") {
			if _, ok := p.tryParseParams(); ok && p.eat("=>") {
				p.parseType()
				return
			}
		}
		p.restore(s)
	}
	// Function type: (x: string) => void — versus a parenthesised
	// type, which parsePrimaryType handles after a failed attempt.
	if p.at("(") {
		s := p.snap()
		if _, ok := p.tryParseParams(); ok && p.eat("=>") {
			p.parseType()
			return
		}
		p.restore(s)
	}
	p.parseUnionType()
	// Type predicate / assertion return types: x is string,
	// asserts v is T (the asserts prefix is in parsePrimaryType).
	if p.eat("is") {
		p.parseType()
		return
	}
	// Conditional type: T extends U ? X : Y
	if p.at("extends") {
		p.next()
		p.parseUnionType()
		if p.eat("?") {
			p.parseType()
			p.eat(":")
			p.parseType()
		}
	}
}

func (p *parser) parseUnionType() {
	p.eat("|")
	p.parseIntersectionType()
	for p.eat("|") {
		p.parseIntersectionType()
	}
}

func (p *parser) parseIntersectionType() {
	p.eat("&")
	p.parsePostfixType()
	for p.eat("&") {
		p.parsePostfixType()
	}
}

func (p *parser) parsePostfixType() {
	p.parsePrimaryType()
	for p.at("[") {
		p.next()
		if !p.at("]") {
			p.skipType() // indexed access T['key'], T[number]
		}
		p.eat("]")
	}
}

func (p *parser) parsePrimaryType() {
	t := p.peek()
	switch {
	case p.at("asserts"):
		p.next()
		p.parsePostfixType()
	case p.at("keyof"), p.at("readonly"), p.at("unique"):
		p.next()
		p.parsePostfixType()
	case p.at("typeof"):
		p.next()
		// typeof entity.name, typeof import('x').Foo
		if p.at("import") {
			p.parsePrimaryType()
			return
		}
		for p.atIdentLike() {
			p.next()
			if !p.eat(".") {
				break
			}
		}
		if p.at("<") {
			p.trySkipTypeArgs()
		}
	case p.at("infer"):
		p.next()
		if p.atIdentLike() {
			p.next()
		}
		if p.eat("extends") {
			p.parseUnionType()
		}
	case p.at("abstract"), p.at("new"):
		// Constructor type: (abstract)? new <T>(...) => T
		p.eat("abstract")
		if p.eat("new") {
			if p.at("<") {
				p.parseTypeParams()
			}
			p.parseParams()
			if p.eat("=>") {
				p.parseType()
			}
			return
		}
		p.parsePostfixType()
	case p.at("import"):
		// import('./mod').Foo<T>
		p.next()
		if p.eat("(") {
			for !p.atEOF() && !p.at(")") {
				p.next()
			}
			p.eat(")")
		}
		for p.eat(".") && p.atIdentLike() {
			p.next()
		}
		if p.at("<") {
			p.trySkipTypeArgs()
		}
	case p.at("{"):
		// Object type or mapped type: balanced braces are exact,
		// since strings/templates inside are single tokens.
		p.skipBalanced("{", "}")
	case p.at("["):
		p.parseTupleType()
	case p.at("("):
		p.next()
		p.parseType()
		p.eat(")")
	case t.Kind == parse.TokString || t.Kind == parse.TokNumber || t.Kind == parse.TokTemplate:
		p.next() // literal type
	case p.at("-") && p.lookahead(1) != "":
		p.next()
		if p.peek().Kind == parse.TokNumber {
			p.next()
		}
	case t.Kind == parse.TokIdent || t.Kind == parse.TokKeyword:
		p.next() // type name (string, Foo, null, undefined, ...)
		for p.eat(".") && p.atIdentLike() {
			p.next()
		}
		if p.at("<") {
			p.trySkipTypeArgs()
		}
	default:
		// Delimiters belong to the caller; anything else is eaten
		// so malformed types cannot stall the parser.
		switch t.Text {
		case ",", ")", "]", "}", ";", ">", ">>", ">>>", "=", ":", "?", "|", "&", "=>", "(", "{":
			return
		}
		if t.Kind != parse.TokEOF {
			p.next()
		}
	}
}

func (p *parser) parseTupleType() {
	p.next() // [
	for !p.atEOF() && !p.at("]") {
		if p.eat(",") {
			continue
		}
		before := p.count
		p.eat("...")
		// Labelled element: name: T or name?: T
		if p.atIdentLike() && (p.lookahead(1) == ":" ||
			(p.lookahead(1) == "?" && p.lookahead(2) == ":")) {
			p.next()
			p.eat("?")
			p.eat(":")
		}
		p.skipType()
		p.eat("?") // optional element
		if p.count == before {
			p.next()
		}
	}
	p.eat("]")
}

// parseParams parses a parameter list tolerantly (declarations) and
// returns nodes from decorators and default values.
func (p *parser) parseParams() []*parse.Node {
	nodes, _ := p.parseParamsInternal(false)
	return nodes
}

// tryParseParams is the speculative form used to recognise arrow
// functions and function types. It does not restore state on
// failure; callers snapshot first.
func (p *parser) tryParseParams() ([]*parse.Node, bool) {
	return p.parseParamsInternal(true)
}

var paramModifiers = map[string]bool{
	"public": true, "private": true, "protected": true,
	"readonly": true, "override": true,
}

func (p *parser) parseParamsInternal(strict bool) ([]*parse.Node, bool) {
	if !p.eat("(") {
		if strict {
			return nil, false
		}
		return []*parse.Node{p.errorNode(p.peek(), "expected parameter list")}, false
	}
	var nodes []*parse.Node
	for !p.atEOF() && !p.at(")") {
		if p.eat(",") {
			continue
		}
		before := p.count
		nodes = append(nodes, p.parseDecorators()...)
		if !strict {
			// Parameter properties: constructor(private svc: Svc)
			for p.atIdentLike() && paramModifiers[p.peek().Text] &&
				isBindingStart(p.lookahead(1)) {
				p.next()
			}
		}
		p.eat("...")
		names, bindNodes := p.parseBindingTarget()
		nodes = append(nodes, bindNodes...)
		if len(names) == 0 {
			if strict {
				return nil, false
			}
			nodes = append(nodes, p.errorNode(p.peek(), "expected parameter"))
			// Resynchronise inside the list: ',' continues, ')'
			// ends, anything else (a body '{', a stray ';' or '}')
			// ends the list and belongs to the caller.
			for !p.atEOF() && !p.at(",") && !p.at(")") && !p.at("{") && !p.at("}") && !p.at(";") {
				p.next()
			}
			if p.eat(",") {
				continue
			}
			break
		}
		p.eat("?") // optional parameter
		if p.eat(":") {
			p.skipType()
		}
		if p.eat("=") {
			nodes = append(nodes, p.parseAssignment().nodes...)
		}
		if strict && !p.at(",") && !p.at(")") {
			return nil, false
		}
		if p.count == before {
			if strict {
				return nil, false
			}
			p.next()
		}
	}
	if !p.eat(")") {
		if strict {
			return nil, false
		}
		// Leave '{' / ';' / '}' for the caller (body or recovery).
	}
	return nodes, true
}
