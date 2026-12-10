package scan

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/DannyahIA/argus/internal/review"
)

// Heuristic thresholds for the static checks. They are deliberately
// conservative: a finding should be worth a human's attention.
const (
	maxFunctionLines   = 50  // a Go function longer than this is flagged
	maxFileLines       = 500 // a file longer than this is flagged
	maxTODOFindings    = 25  // cap so one messy repo cannot flood the report
	maxFindingsPerFile = 50  // safety cap per file across all line checks
)

var todoPattern = regexp.MustCompile(`\b(TODO|FIXME|HACK|XXX)\b`)

// RunStaticChecks executes every deterministic check on the collected
// files and returns the findings. No network, no LLM, no writes.
func RunStaticChecks(root string, files []File) []review.Finding {
	var findings []review.Finding

	if !HasREADME(root) {
		findings = append(findings, review.Finding{
			Severity:   review.SeverityInfo,
			File:       "README.md",
			Category:   "missing-readme",
			Message:    "Repository has no README.md",
			Suggestion: "Add a README explaining what the project does and how to run it.",
			Source:     "static",
		})
	}

	todoCount := 0
	for _, f := range files {
		content, err := os.ReadFile(f.Path)
		if err != nil {
			continue
		}
		findings = append(findings, checkTODOs(f, content, &todoCount)...)
		findings = append(findings, checkFileSize(f, content)...)
		if f.IsGo() && !f.IsTest() {
			findings = append(findings, checkGoFile(f, content)...)
		}
	}

	findings = append(findings, checkMissingTests(root, files)...)
	findings = append(findings, checkGoFmt(files)...)
	return findings
}

// checkTODOs flags leftover task markers in code comments. For Go
// files only comments are scanned (via the AST), so the word inside a
// string literal or test data is not flagged. For other languages the
// check is line-based, which is a documented heuristic.
func checkTODOs(f File, content []byte, count *int) []review.Finding {
	if f.IsGo() {
		return checkTODOsInGoComments(f, content, count)
	}
	var out []review.Finding
	sc := bufio.NewScanner(bytes.NewReader(content))
	line := 0
	for sc.Scan() {
		line++
		if *count >= maxTODOFindings {
			return out
		}
		if m := todoPattern.FindString(sc.Text()); m != "" {
			*count++
			out = append(out, todoFinding(f, line, m))
		}
	}
	return out
}

func todoFinding(f File, line int, marker string) review.Finding {
	return review.Finding{
		Severity:   review.SeverityInfo,
		File:       f.Rel,
		Line:       line,
		Category:   "todo",
		Message:    fmt.Sprintf("%s marker left in code", marker),
		Suggestion: "Resolve it or track it as an issue so it does not rot.",
		Source:     "static",
	}
}

// checkTODOsInGoComments scans only comment text, using positions
// from the parser so the reported line is exact.
func checkTODOsInGoComments(f File, content []byte, count *int) []review.Finding {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, f.Path, content, parser.ParseComments)
	if err != nil {
		return nil
	}
	var out []review.Finding
	for _, group := range node.Comments {
		for _, comment := range group.List {
			if *count >= maxTODOFindings {
				return out
			}
			if m := todoPattern.FindString(comment.Text); m != "" {
				*count++
				out = append(out, todoFinding(f, fset.Position(comment.Pos()).Line, m))
			}
		}
	}
	return out
}

// checkFileSize flags files that grew past a readable size.
func checkFileSize(f File, content []byte) []review.Finding {
	lines := bytes.Count(content, []byte("\n")) + 1
	if lines <= maxFileLines {
		return nil
	}
	return []review.Finding{{
		Severity:   review.SeverityInfo,
		File:       f.Rel,
		Category:   "large-file",
		Message:    fmt.Sprintf("File has %d lines (over %d)", lines, maxFileLines),
		Suggestion: "Consider splitting it into smaller, focused files.",
		Source:     "static",
	}}
}

// checkGoFile parses one Go source file and flags long functions.
// Parse errors are reported as a single info finding — a file that
// does not parse is worth knowing about, but must not stop the review.
func checkGoFile(f File, content []byte) []review.Finding {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, f.Path, content, 0)
	if err != nil {
		return []review.Finding{{
			Severity:   review.SeverityInfo,
			File:       f.Rel,
			Category:   "parse-error",
			Message:    fmt.Sprintf("Could not parse Go file: %v", err),
			Suggestion: "Fix the syntax error so go vet and the compiler can run.",
			Source:     "static",
		}}
	}
	var out []review.Finding
	for _, decl := range node.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		start := fset.Position(fn.Pos()).Line
		end := fset.Position(fn.End()).Line
		lines := end - start + 1
		if lines > maxFunctionLines {
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				name = "method " + name
			}
			out = append(out, review.Finding{
				Severity:   review.SeverityWarning,
				File:       f.Rel,
				Line:       start,
				Category:   "long-function",
				Message:    fmt.Sprintf("Function %s is %d lines long (over %d)", name, lines, maxFunctionLines),
				Suggestion: "Consider splitting it into smaller functions with a single responsibility.",
				Source:     "static",
			})
		}
	}
	return out
}

// checkMissingTests flags Go source files that have code but live in a
// package with no test files at all. Go tests are per-package, not
// per-file, so requiring a <base>_test.go sibling would be a false
// positive for any package with shared test files.
func checkMissingTests(root string, files []File) []review.Finding {
	dirsWithTests := map[string]bool{}
	for _, f := range files {
		if f.IsTest() {
			dirsWithTests[filepath.Dir(f.Rel)] = true
		}
	}
	var out []review.Finding
	for _, f := range files {
		if !f.IsGo() || f.IsTest() {
			continue
		}
		if dirsWithTests[filepath.Dir(f.Rel)] {
			continue
		}
		// Only flag files that actually contain functions.
		if !goFileHasFunctions(f.Path) {
			continue
		}
		out = append(out, review.Finding{
			Severity:   review.SeverityInfo,
			File:       f.Rel,
			Category:   "missing-test",
			Message:    "Package has no test files",
			Suggestion: fmt.Sprintf("Add a %s_test.go covering the main paths.", strings.TrimSuffix(filepath.Base(f.Rel), ".go")),
			Source:     "static",
		})
	}
	return out
}

func goFileHasFunctions(path string) bool {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return false
	}
	for _, decl := range node.Decls {
		if _, ok := decl.(*ast.FuncDecl); ok {
			return true
		}
	}
	return false
}

// checkGoFmt runs `gofmt -l` (read-only) over the Go files and flags
// any file that is not formatted. If gofmt is unavailable the check
// is silently skipped — formatting is a nice-to-have, not a blocker.
func checkGoFmt(files []File) []review.Finding {
	var goFiles []string
	for _, f := range files {
		if f.IsGo() {
			goFiles = append(goFiles, f.Path)
		}
	}
	if len(goFiles) == 0 {
		return nil
	}
	unformatted := runGoFmt(goFiles)
	var out []review.Finding
	byPath := map[string]string{}
	for _, f := range files {
		byPath[f.Path] = f.Rel
	}
	for _, path := range unformatted {
		rel, ok := byPath[path]
		if !ok {
			rel = path
		}
		out = append(out, review.Finding{
			Severity:   review.SeverityInfo,
			File:       rel,
			Category:   "format",
			Message:    "File is not gofmt-formatted",
			Suggestion: "Run `gofmt -w` on it.",
			Source:     "static",
		})
	}
	return out
}
