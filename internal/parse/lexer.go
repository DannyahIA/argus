package parse

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token kinds produced by Lexer.
const (
	TokEOF      = "eof"
	TokIdent    = "ident"
	TokKeyword  = "keyword"
	TokNumber   = "number"
	TokString   = "string"
	TokTemplate = "template"
	TokRegex    = "regex"
	TokPunct    = "punct"
	TokJSXText  = "jsx_text"
)

// Token is one lexed token. Text is the raw source slice; Value is
// the decoded contents for string tokens (quotes removed, common
// escapes resolved) and the raw inner text for templates. Line and
// Column are 1-based (column counts runes); EndLine is the line the
// token ends on.
type Token struct {
	Kind    string
	Text    string
	Value   string
	Line    int
	Column  int
	EndLine int
}

// Spec is the table that drives the generic lexer for one language.
// Adding a language means supplying a table (plus its parser), not a
// new scanner.
type Spec struct {
	// Keywords are identifier-shaped words reported as TokKeyword.
	// Parsers may still treat them contextually (TypeScript does).
	Keywords map[string]bool
	// Operators are multi-character punctuation, matched longest
	// first regardless of the order given here.
	Operators []string
	// LineComment starts a comment running to end of line ("//").
	LineComment string
	// BlockComment is the open/close pair for block comments.
	BlockComment [2]string
	// RegexLiterals enables /pattern/flags scanning, using the
	// previous token to tell a regex apart from division.
	RegexLiterals bool
	// TemplateLiterals enables `...${expr}...` scanning as one token.
	TemplateLiterals bool
	// HashIdent lexes #name as a single identifier (private fields).
	HashIdent bool
}

// Lexer is a table-driven scanner over one source string. It is
// pull-based: the parser asks for one token at a time, may snapshot
// and restore the state for speculative parsing, and may switch on
// JSXText mode while inside JSX children.
type Lexer struct {
	src  string
	spec Spec
	ops  []string // operators, longest first

	pos  int // byte offset
	line int
	col  int

	prev    Token
	hasPrev bool

	// JSXText, when true, makes Next return raw text runs (up to the
	// next '<' or '{') as TokJSXText instead of tokenising them, so
	// prose containing slashes, quotes or apostrophes cannot break
	// the parse. The parser toggles it around JSX children.
	JSXText bool
}

// NewLexer returns a lexer for src driven by spec.
func NewLexer(src string, spec Spec) *Lexer {
	ops := append([]string(nil), spec.Operators...)
	sort.Slice(ops, func(i, j int) bool { return len(ops[i]) > len(ops[j]) })
	l := &Lexer{src: src, spec: spec, ops: ops, line: 1, col: 1}
	// Byte-order mark, if present.
	if strings.HasPrefix(src, "\ufeff") {
		l.advance()
	}
	// Hashbang line, if present.
	if strings.HasPrefix(src, "#!") {
		for l.pos < len(src) && src[l.pos] != '\n' {
			l.advance()
		}
	}
	return l
}

// State is a snapshot of the lexer, for speculative parsing.
type State struct {
	pos, line, col int
	prev           Token
	hasPrev        bool
	jsxText        bool
}

// Snapshot captures the lexer state.
func (l *Lexer) Snapshot() State {
	return State{pos: l.pos, line: l.line, col: l.col, prev: l.prev, hasPrev: l.hasPrev, jsxText: l.JSXText}
}

// Restore rewinds the lexer to a snapshot.
func (l *Lexer) Restore(s State) {
	l.pos, l.line, l.col = s.pos, s.line, s.col
	l.prev, l.hasPrev, l.JSXText = s.prev, s.hasPrev, s.jsxText
}

// advance consumes one rune, tracking line/column.
func (l *Lexer) advance() rune {
	if l.pos >= len(l.src) {
		return 0
	}
	r, size := utf8.DecodeRuneInString(l.src[l.pos:])
	l.pos += size
	if r == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return r
}

func (l *Lexer) peekByte(off int) byte {
	if l.pos+off < len(l.src) {
		return l.src[l.pos+off]
	}
	return 0
}

func (l *Lexer) rest() string { return l.src[l.pos:] }

// skipSpaceAndComments consumes whitespace and comments. It reports
// whether anything was consumed (so callers can loop).
func (l *Lexer) skipSpaceAndComments() bool {
	consumed := false
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f' {
			l.advance()
			consumed = true
			continue
		}
		if l.spec.LineComment != "" && strings.HasPrefix(l.rest(), l.spec.LineComment) {
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.advance()
			}
			consumed = true
			continue
		}
		if l.spec.BlockComment[0] != "" && strings.HasPrefix(l.rest(), l.spec.BlockComment[0]) {
			end := l.spec.BlockComment[1]
			for range l.spec.BlockComment[0] {
				l.advance()
			}
			for l.pos < len(l.src) && !strings.HasPrefix(l.rest(), end) {
				l.advance()
			}
			for range end {
				l.advance()
			}
			consumed = true
			continue
		}
		break
	}
	return consumed
}

func isIdentStart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r)
}

func isIdentPart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// regexAllowed decides, from the previous token, whether a '/' opens
// a regex literal rather than being division. This is the standard
// heuristic: a regex may start where an operand is expected.
func (l *Lexer) regexAllowed() bool {
	if !l.hasPrev {
		return true
	}
	p := l.prev
	switch p.Kind {
	case TokIdent, TokNumber, TokString, TokTemplate, TokRegex, TokJSXText:
		return false
	case TokKeyword:
		switch p.Text {
		case "this", "super", "true", "false", "null", "undefined":
			return false
		}
		return true
	case TokPunct:
		switch p.Text {
		case ")", "]", "}", "++", "--", ".":
			// '}' is ambiguous (block end vs object literal), but
			// treating a following '/' as division keeps JSX
			// self-closing tags after {expr} intact
			// (<Header title={x} />), which matters far more often
			// than a regex statement right after a block.
			return false
		}
		return true
	}
	return true
}

// Next returns the next token. At end of input it returns TokEOF
// (repeatedly, without advancing).
func (l *Lexer) Next() Token {
	tok := l.next()
	if tok.Kind != TokEOF {
		l.prev, l.hasPrev = tok, true
	}
	return tok
}

func (l *Lexer) next() Token {
	if l.JSXText {
		return l.nextJSXText()
	}
	l.skipSpaceAndComments()
	line, col := l.line, l.col
	if l.pos >= len(l.src) {
		return Token{Kind: TokEOF, Line: line, Column: col, EndLine: line}
	}
	start := l.pos
	c := l.src[l.pos]

	// Identifiers and keywords (including #private).
	if l.spec.HashIdent && c == '#' && isIdentStart(rune(l.peekByte(1))) {
		l.advance()
		for l.pos < len(l.src) {
			r, _ := utf8.DecodeRuneInString(l.rest())
			if !isIdentPart(r) {
				break
			}
			l.advance()
		}
		return Token{Kind: TokIdent, Text: l.src[start:l.pos], Line: line, Column: col, EndLine: l.line}
	}
	if r, _ := utf8.DecodeRuneInString(l.rest()); isIdentStart(r) {
		for l.pos < len(l.src) {
			r, _ := utf8.DecodeRuneInString(l.rest())
			if !isIdentPart(r) {
				break
			}
			l.advance()
		}
		text := l.src[start:l.pos]
		kind := TokIdent
		if l.spec.Keywords[text] {
			kind = TokKeyword
		}
		return Token{Kind: kind, Text: text, Line: line, Column: col, EndLine: l.line}
	}

	// Numbers: hex/binary/octal, decimals, exponents, bigint suffix,
	// '_' separators. Kept permissive; exact validity is not checked.
	if c >= '0' && c <= '9' || (c == '.' && l.peekByte(1) >= '0' && l.peekByte(1) <= '9') {
		for l.pos < len(l.src) {
			b := l.src[l.pos]
			if b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b == '.' {
				// Stop "1.toString()" from eating the member dot:
				// a '.' not followed by a digit ends the number,
				// unless it is the first '.' of a fraction.
				if b == '.' {
					next := l.peekByte(1)
					if !(next >= '0' && next <= '9') && strings.Contains(l.src[start:l.pos], ".") {
						break
					}
					if !(next >= '0' && next <= '9') && l.peekByte(1) != 0 && isIdentStart(rune(next)) {
						break
					}
				}
				l.advance()
				// Exponent sign: 1e-5, 1e+5.
				if (b == 'e' || b == 'E') && (l.peekByte(0) == '+' || l.peekByte(0) == '-') {
					l.advance()
				}
				continue
			}
			break
		}
		return Token{Kind: TokNumber, Text: l.src[start:l.pos], Line: line, Column: col, EndLine: l.line}
	}

	// Strings.
	if c == '\'' || c == '"' {
		return l.scanString(c, line, col)
	}

	// Template literals.
	if c == '`' && l.spec.TemplateLiterals {
		return l.scanTemplate(line, col)
	}

	// Regex literals. A '/' that does not close on the same line
	// falls back to punctuation (division or a stray slash).
	// "</name>" is a JSX closing tag, not a regex: after '<', a '/'
	// followed by a name or '>' stays punctuation.
	closingTag := l.hasPrev && l.prev.Kind == TokPunct && l.prev.Text == "<" &&
		(isIdentStart(rune(l.peekByte(1))) || l.peekByte(1) == '>')
	if c == '/' && !closingTag && l.spec.RegexLiterals && l.regexAllowed() && l.peekByte(1) != '/' && l.peekByte(1) != '*' && l.peekByte(1) != '=' {
		if tok, ok := l.scanRegex(line, col); ok {
			return tok
		}
	}

	// Operators from the table, longest first. "?." before a digit
	// is a ternary '?' plus a fraction, not optional chaining.
	for _, op := range l.ops {
		if strings.HasPrefix(l.rest(), op) {
			if op == "?." {
				n := l.peekByte(2)
				if n >= '0' && n <= '9' {
					continue
				}
			}
			for range op {
				l.advance()
			}
			return Token{Kind: TokPunct, Text: op, Line: line, Column: col, EndLine: l.line}
		}
	}

	// Any other single rune is punctuation.
	l.advance()
	return Token{Kind: TokPunct, Text: l.src[start:l.pos], Line: line, Column: col, EndLine: l.line}
}

// nextJSXText lexes inside JSX children: '<' and '{' are structural,
// everything else up to the next '<' or '{' is one text token.
func (l *Lexer) nextJSXText() Token {
	line, col := l.line, l.col
	if l.pos >= len(l.src) {
		return Token{Kind: TokEOF, Line: line, Column: col, EndLine: line}
	}
	c := l.src[l.pos]
	if c == '<' || c == '{' {
		l.advance()
		return Token{Kind: TokPunct, Text: string(c), Line: line, Column: col, EndLine: l.line}
	}
	start := l.pos
	for l.pos < len(l.src) {
		b := l.src[l.pos]
		if b == '<' || b == '{' {
			break
		}
		l.advance()
	}
	return Token{Kind: TokJSXText, Text: l.src[start:l.pos], Line: line, Column: col, EndLine: l.line}
}

func (l *Lexer) scanString(quote byte, line, col int) Token {
	start := l.pos
	l.advance() // opening quote
	var val strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == quote {
			l.advance()
			break
		}
		if c == '\n' {
			break // unterminated: end the token, parser recovers
		}
		if c == '\\' {
			l.advance()
			if l.pos >= len(l.src) {
				break
			}
			esc := l.src[l.pos]
			l.advance()
			switch esc {
			case 'n':
				val.WriteByte('\n')
			case 't':
				val.WriteByte('\t')
			case 'r':
				val.WriteByte('\r')
			case '\n':
				// line continuation
			default:
				// \\, \', \", \/, \uXXXX (kept raw), anything else:
				// the escaped character itself is close enough for
				// module specifiers and member names.
				val.WriteByte(esc)
			}
			continue
		}
		r, _ := utf8.DecodeRuneInString(l.rest())
		val.WriteRune(r)
		l.advance()
	}
	return Token{Kind: TokString, Text: l.src[start:l.pos], Value: val.String(), Line: line, Column: col, EndLine: l.line}
}

// scanTemplate consumes a whole `...${...}...` literal, tracking
// interpolation nesting (including nested templates and strings) so
// the closing backtick is found correctly. The parser later extracts
// the ${...} expressions to look for calls inside them.
func (l *Lexer) scanTemplate(line, col int) Token {
	start := l.pos
	l.advance() // opening backtick
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '\\' {
			l.advance()
			l.advance()
			continue
		}
		if c == '`' {
			l.advance()
			break
		}
		if c == '$' && l.peekByte(1) == '{' {
			l.advance()
			l.advance()
			l.scanInterpolation()
			continue
		}
		l.advance()
	}
	text := l.src[start:l.pos]
	value := strings.TrimSuffix(strings.TrimPrefix(text, "`"), "`")
	return Token{Kind: TokTemplate, Text: text, Value: value, Line: line, Column: col, EndLine: l.line}
}

// scanInterpolation consumes up to and including the '}' matching an
// already-consumed '${', skipping nested strings/templates/comments.
func (l *Lexer) scanInterpolation() {
	depth := 1
	for l.pos < len(l.src) && depth > 0 {
		c := l.src[l.pos]
		switch {
		case c == '{':
			depth++
			l.advance()
		case c == '}':
			depth--
			l.advance()
		case c == '\'' || c == '"':
			l.scanString(c, l.line, l.col)
		case c == '`':
			l.scanTemplate(l.line, l.col)
		case c == '/' && l.peekByte(1) == '/':
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.advance()
			}
		case c == '/' && l.peekByte(1) == '*':
			l.advance()
			l.advance()
			for l.pos < len(l.src) && !(l.src[l.pos] == '*' && l.peekByte(1) == '/') {
				l.advance()
			}
			l.advance()
			l.advance()
		default:
			l.advance()
		}
	}
}

func (l *Lexer) scanRegex(line, col int) (Token, bool) {
	// Look ahead without consuming: the pattern must close on this
	// line. Character classes [...] may contain '/'.
	i := l.pos + 1
	inClass := false
	for i < len(l.src) {
		c := l.src[i]
		if c == '\n' {
			return Token{}, false
		}
		if c == '\\' {
			i += 2
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			// Consume pattern and flags.
			start := l.pos
			for l.pos <= i {
				l.advance()
			}
			for l.pos < len(l.src) {
				r, _ := utf8.DecodeRuneInString(l.rest())
				if !isIdentPart(r) {
					break
				}
				l.advance()
			}
			return Token{Kind: TokRegex, Text: l.src[start:l.pos], Line: line, Column: col, EndLine: l.line}, true
		}
		i++
	}
	return Token{}, false
}
