package parse

import (
	"reflect"
	"testing"
)

func tree() *Node {
	root := NewNode("program", "", 1, 1)
	fn := NewNode("function", "main", 1, 1)
	call := NewNode("call", "helper", 2, 3)
	nested := NewNode("call", "inner", 2, 10)
	call.Children = []*Node{nested}
	fn.Children = []*Node{call}
	other := NewNode("function", "util", 5, 1)
	root.Children = []*Node{fn, other}
	return root
}

func TestWalkPreOrder(t *testing.T) {
	var got []string
	tree().Walk(func(n *Node) { got = append(got, n.Kind+":"+n.Name) })
	want := []string{"program:", "function:main", "call:helper", "call:inner", "function:util"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Walk order = %v, want %v", got, want)
	}
}

func TestQueryDocumentOrder(t *testing.T) {
	root := tree()
	var calls []string
	for _, n := range Query(root, "call") {
		calls = append(calls, n.Name)
	}
	if want := []string{"helper", "inner"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("Query(call) = %v, want %v", calls, want)
	}
	if got := Query(root, "class"); got != nil {
		t.Errorf("Query(class) = %v, want nil", got)
	}
	if got := Query(nil, "call"); got != nil {
		t.Errorf("Query(nil) = %v, want nil", got)
	}
}

func TestWalkNilSafe(t *testing.T) {
	var n *Node
	n.Walk(func(*Node) { t.Error("fn called on nil node") })
	tree().Walk(nil)
}

func TestNewNodeAttrsInitialised(t *testing.T) {
	n := NewNode("import", "./x", 3, 2)
	if n.Attrs == nil {
		t.Fatal("Attrs is nil")
	}
	n.Attrs["source"] = "./x" // must not panic
	if n.Line != 3 || n.Column != 2 || n.EndLine != 3 {
		t.Errorf("position = %d:%d-%d, want 3:2-3", n.Line, n.Column, n.EndLine)
	}
}

func TestLexerTableDriven(t *testing.T) {
	spec := Spec{
		Keywords:         map[string]bool{"const": true},
		Operators:        []string{"=>", "==="},
		LineComment:      "//",
		BlockComment:     [2]string{"/*", "*/"},
		RegexLiterals:    true,
		TemplateLiterals: true,
		HashIdent:        true,
	}
	lex := NewLexer("const x = a === b; // note\n/* multi\nline */ #priv = /re\\/x/gi;", spec)
	var kinds []string
	for {
		tok := lex.Next()
		if tok.Kind == TokEOF {
			break
		}
		kinds = append(kinds, tok.Kind+":"+tok.Text)
	}
	want := []string{
		"keyword:const", "ident:x", "punct:=", "ident:a", "punct:===",
		"ident:b", "punct:;", "ident:#priv", "punct:=", "regex:/re\\/x/gi",
		"punct:;",
	}
	if !reflect.DeepEqual(kinds, want) {
		t.Errorf("tokens = %v\nwant %v", kinds, want)
	}
}

func TestLexerPositionsAndStrings(t *testing.T) {
	lex := NewLexer("ab\n  'it\\'s'", Spec{})
	first := lex.Next()
	if first.Line != 1 || first.Column != 1 {
		t.Errorf("first token at %d:%d, want 1:1", first.Line, first.Column)
	}
	str := lex.Next()
	if str.Kind != TokString || str.Value != "it's" {
		t.Errorf("string token = %+v, want value %q", str, "it's")
	}
	if str.Line != 2 || str.Column != 3 {
		t.Errorf("string token at %d:%d, want 2:3", str.Line, str.Column)
	}
}

func TestLexerSnapshotRestore(t *testing.T) {
	lex := NewLexer("a b c", Spec{})
	lex.Next()
	s := lex.Snapshot()
	if tok := lex.Next(); tok.Text != "b" {
		t.Fatalf("token = %q, want b", tok.Text)
	}
	lex.Restore(s)
	if tok := lex.Next(); tok.Text != "b" {
		t.Errorf("after restore token = %q, want b", tok.Text)
	}
}

func TestLexerRegexVersusDivision(t *testing.T) {
	lex := NewLexer("x = a / b; y = /re/.test(s);", Spec{RegexLiterals: true})
	var texts []string
	for {
		tok := lex.Next()
		if tok.Kind == TokEOF {
			break
		}
		texts = append(texts, tok.Kind+":"+tok.Text)
	}
	want := []string{
		"ident:x", "punct:=", "ident:a", "punct:/", "ident:b", "punct:;",
		"ident:y", "punct:=", "regex:/re/", "punct:.", "ident:test",
		"punct:(", "ident:s", "punct:)", "punct:;",
	}
	if !reflect.DeepEqual(texts, want) {
		t.Errorf("tokens = %v\nwant %v", texts, want)
	}
}
