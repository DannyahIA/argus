package main

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	valueFlags := map[string]bool{"provider": true, "model": true, "out": true}
	cases := []struct {
		name      string
		args      []string
		wantFlags []string
		wantPos   []string
	}{
		{
			name:      "flags after path",
			args:      []string{".", "--no-llm", "--out", "r.md"},
			wantFlags: []string{"--no-llm", "--out", "r.md"},
			wantPos:   []string{"."},
		},
		{
			name:      "flags before path",
			args:      []string{"--provider", "gemini", "--model", "m", "./repo"},
			wantFlags: []string{"--provider", "gemini", "--model", "m"},
			wantPos:   []string{"./repo"},
		},
		{
			name:      "equals form",
			args:      []string{"--provider=gemini", "--out=r.md", "."},
			wantFlags: []string{"--provider=gemini", "--out=r.md"},
			wantPos:   []string{"."},
		},
		{
			name:      "path only",
			args:      []string{"./repo"},
			wantFlags: nil,
			wantPos:   []string{"./repo"},
		},
		{
			name:      "no args",
			args:      nil,
			wantFlags: nil,
			wantPos:   nil,
		},
	}
	for _, c := range cases {
		gotFlags, gotPos := splitArgs(c.args, valueFlags)
		if !reflect.DeepEqual(gotFlags, c.wantFlags) {
			t.Errorf("%s: flags = %v, want %v", c.name, gotFlags, c.wantFlags)
		}
		if !reflect.DeepEqual(gotPos, c.wantPos) {
			t.Errorf("%s: positionals = %v, want %v", c.name, gotPos, c.wantPos)
		}
	}
}
