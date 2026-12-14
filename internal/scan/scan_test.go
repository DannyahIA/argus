package scan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DannyahIA/argus/internal/review"
)

// writeFixture creates a small repo under t.TempDir() for the checks.
func writeFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"README.md": "# fixture\n",
		"go.mod":    "module example.com/fixture\n\ngo 1.23\n",
		"main.go": `package main

import "fmt"

// TODO: remove this debug print
func main() {
	fmt.Println("hello")
	for i := 0; i < 10; i++ {
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
		fmt.Println(i)
	}
}
`,
		"util.go": `package main

func Add(a, b int) int {
	return a + b
}
`,
		"util_test.go": `package main

import "testing"

func TestAdd(t *testing.T) {
	if Add(1, 2) != 3 {
		t.Fatal("bad add")
	}
}
`,
		"notes.txt": "not code\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A vendor dir and a .git dir must be skipped.
	for _, dir := range []string{"vendor/pkg", ".git/objects"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "vendor/pkg/x.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCollectSkipsNonCodeAndSkippedDirs(t *testing.T) {
	root := writeFixture(t)
	files, skipped, err := Collect(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rels := map[string]bool{}
	for _, f := range files {
		rels[f.Rel] = true
	}
	for _, want := range []string{"main.go", "util.go", "util_test.go"} {
		if !rels[want] {
			t.Errorf("expected %s to be collected", want)
		}
	}
	for _, notWant := range []string{"notes.txt", "README.md", "go.mod", "vendor/pkg/x.go"} {
		if rels[notWant] {
			t.Errorf("did not expect %s to be collected", notWant)
		}
	}
	if skipped != 0 {
		t.Errorf("expected 0 skipped files, got %d", skipped)
	}
}

func TestCollectMissingDir(t *testing.T) {
	if _, _, err := Collect("/nonexistent-argus-path"); err == nil {
		t.Fatal("expected an error for a missing directory")
	}
}

func TestRunStaticChecks(t *testing.T) {
	root := writeFixture(t)
	files, _, err := Collect(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	findings := RunStaticChecks(root, files)

	byCategory := map[string][]review.Finding{}
	for _, f := range findings {
		byCategory[f.Category] = append(byCategory[f.Category], f)
	}

	if len(byCategory["todo"]) != 1 {
		t.Errorf("expected 1 todo finding, got %d: %+v", len(byCategory["todo"]), byCategory["todo"])
	}
	if len(byCategory["long-function"]) != 1 {
		t.Errorf("expected 1 long-function finding (main is >50 lines), got %d", len(byCategory["long-function"]))
	}
	// The fixture package has util_test.go, so no file is flagged for
	// missing tests — Go tests are per-package, not per-file.
	if len(byCategory["missing-test"]) != 0 {
		t.Errorf("expected 0 missing-test findings (package has tests), got %+v", byCategory["missing-test"])
	}
	if len(byCategory["missing-readme"]) != 0 {
		t.Errorf("fixture has a README, expected no missing-readme finding")
	}
	// Every finding must carry source "static" and a non-empty message.
	for _, f := range findings {
		if f.Source != "static" {
			t.Errorf("finding %+v has wrong source %q", f, f.Source)
		}
		if strings.TrimSpace(f.Message) == "" {
			t.Errorf("finding %+v has an empty message", f)
		}
	}
}

func TestRunStaticChecksMissingTestsInUntestedPackage(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc Add(x, y int) int {\n\treturn x + y\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, _, err := Collect(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	findings := RunStaticChecks(root, files)
	found := false
	for _, f := range findings {
		if f.Category == "missing-test" && f.File == "a.go" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a missing-test finding for a.go in a package without tests, got %+v", findings)
	}
}

func TestRunStaticChecksMissingREADME(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, _, err := Collect(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	findings := RunStaticChecks(root, files)
	found := false
	for _, f := range findings {
		if f.Category == "missing-readme" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a missing-readme finding, got %+v", findings)
	}
}

func TestExtractTestOutput(t *testing.T) {
	raw := "{\"Time\":\"2026-12-10T19:05:15Z\",\"Action\":\"output\",\"Package\":\"example.com/demo\",\"Output\":\"FAIL\\texample.com/demo [build failed]\\n\"}\n" +
		"{\"Time\":\"2026-12-10T19:05:15Z\",\"Action\":\"output\",\"Package\":\"example.com/demo\",\"Output\":\"# example.com/demo\\n./main.go:77:2: bad printf\\n\"}\n"
	got := extractTestOutput(raw)
	if !strings.Contains(got, "FAIL\texample.com/demo [build failed]") {
		t.Errorf("expected FAIL line in output, got %q", got)
	}
	if !strings.Contains(got, "./main.go:77:2: bad printf") {
		t.Errorf("expected build error in output, got %q", got)
	}
	if strings.Contains(got, "\"Action\"") {
		t.Errorf("output must not contain raw JSON, got %q", got)
	}
}

func TestIsGoProject(t *testing.T) {
	root := writeFixture(t)
	if !IsGoProject(root) {
		t.Error("fixture has go.mod, expected IsGoProject == true")
	}
	empty := t.TempDir()
	if IsGoProject(empty) {
		t.Error("empty dir must not be a Go project")
	}
}

// B2: a symlinked source file must not be collected — its target
// lives outside the reviewed tree and would be sent to the LLM.
func TestCollectSkipsSymlinks(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "evil.go")
	if err := os.WriteFile(target, []byte("package evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	files, skipped, err := Collect(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Rel != "main.go" {
		t.Fatalf("expected only main.go, got %+v", files)
	}
	if skipped != 1 {
		t.Errorf("symlink should count as skipped, got %d", skipped)
	}
}
