package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/DannyahIA/argus/internal/review"
)

const (
	vetTimeout  = 120 * time.Second
	testTimeout = 180 * time.Second
)

// runGoFmt returns the subset of paths that `gofmt -l` reports as
// unformatted. It never writes anything.
func runGoFmt(paths []string) []string {
	args := append([]string{"-l"}, paths...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gofmt", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	// gofmt exits non-zero when any one file has a syntax error but
	// still lists the others, so the output is used either way. A
	// missing gofmt simply produces none.
	_ = cmd.Run()
	var unformatted []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			unformatted = append(unformatted, line)
		}
	}
	return unformatted
}

// goToolAvailable reports whether the Go toolchain is on PATH.
// When it is not, vet/test checks are skipped entirely instead of
// producing confusing empty findings.
func goToolAvailable() bool {
	_, err := exec.LookPath("go")
	return err == nil
}

var sensitiveEnv = regexp.MustCompile(`(?i)(KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL)`)

// toolEnv is the environment for go commands on reviewed code:
// credential-looking variables are dropped and no other toolchain is
// downloaded. This limits exposure; it is not a sandbox.
func toolEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !sensitiveEnv.MatchString(name) {
			env = append(env, kv)
		}
	}
	return append(env, "GOTOOLCHAIN=local")
}

// vetLine matches `go vet` output lines: file.go:line:col: message
var vetLine = regexp.MustCompile(`^(.+\.go):(\d+):\d+:\s*(.*)$`)

// RunGoVet runs `go vet ./...` (read-only) in root and converts each
// reported issue into a warning finding. A clean run returns no
// findings. When the Go toolchain is unavailable the check is skipped
// (nil), not faked.
func RunGoVet(ctx context.Context, root string, redact func(string) string) []review.Finding {
	if !goToolAvailable() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, vetTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "vet", "./...")
	cmd.Dir = root
	cmd.Env = append(toolEnv(), "CGO_ENABLED=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	combined := redact(strings.TrimSpace(stdout.String() + "\n" + stderr.String()))
	if err == nil {
		return nil
	}
	var findings []review.Finding
	for _, line := range strings.Split(combined, "\n") {
		m := vetLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		findings = append(findings, review.Finding{
			Severity:   review.SeverityWarning,
			File:       strings.TrimPrefix(m[1], "./"),
			Line:       atoi(m[2]),
			Category:   "go-vet",
			Message:    strings.TrimSpace(m[3]),
			Suggestion: "Fix the issue reported by `go vet`.",
			Source:     "static",
		})
	}
	if len(findings) == 0 {
		findings = append(findings, vetFallbackFinding(combined))
	}
	return findings
}

// vetFallbackFinding covers a vet failure with no parseable lines
// (for example a package that does not compile). It never produces
// an empty message.
func vetFallbackFinding(combined string) review.Finding {
	msg := "go vet failed"
	if strings.TrimSpace(combined) != "" {
		msg += ": " + oneLine(truncate(combined, 500))
	} else {
		msg += " (no output — run `go vet ./...` manually to see why)"
	}
	return review.Finding{
		Severity:   review.SeverityWarning,
		Category:   "go-vet",
		Message:    msg,
		Suggestion: "Run `go vet ./...` in the repository and fix the reported issues.",
		Source:     "static",
	}
}

// testEvent is one JSON line of `go test -json` output.
type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// RunGoTest runs `go test -json ./...` (read-only) in root. A passing
// run returns no findings. Each failing package becomes one critical
// finding listing the failing tests. The -json format is used because
// plain text output does not reliably attribute a failing test to its
// package (the FAIL line comes after the test lines). When the Go
// toolchain is unavailable the check is skipped (nil), not faked.
func RunGoTest(ctx context.Context, root string, redact func(string) string) []review.Finding {
	if !goToolAvailable() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "./...")
	cmd.Dir = root
	cmd.Env = toolEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		return nil
	}
	failedTests := parseFailingTests(stdout.Bytes())
	if len(failedTests) == 0 {
		return []review.Finding{testFallbackFinding(stdout.String(), stderr.String(), redact)}
	}
	var findings []review.Finding
	for pkg, tests := range failedTests {
		findings = append(findings, review.Finding{
			Severity:   review.SeverityCritical,
			File:       pkg,
			Category:   "go-test",
			Message:    fmt.Sprintf("Tests failing in package %s: %s", pkg, strings.Join(tests, ", ")),
			Suggestion: "Run `go test ./...` in the repository and fix the failing tests.",
			Source:     "static",
		})
	}
	return findings
}

// parseFailingTests extracts failing test names per package from
// `go test -json` output, deduplicated.
func parseFailingTests(jsonOutput []byte) map[string][]string {
	failedTests := map[string][]string{}
	seen := map[string]bool{}
	dec := json.NewDecoder(bytes.NewReader(jsonOutput))
	for {
		var ev testEvent
		if err := dec.Decode(&ev); err != nil {
			break
		}
		if ev.Action == "fail" && ev.Test != "" {
			key := ev.Package + "\x00" + ev.Test
			if !seen[key] {
				seen[key] = true
				failedTests[ev.Package] = append(failedTests[ev.Package], ev.Test)
			}
		}
	}
	return failedTests
}

// testFallbackFinding covers a test failure with no parseable failing
// tests (for example a build failure). It never produces an empty
// message. The raw output of `go test -json` is a stream of JSON
// events, so the human-readable text is extracted from the Output
// fields instead of dumping JSON into the report.
func testFallbackFinding(stdout, stderr string, redact func(string) string) review.Finding {
	// On a build failure, `go test -json` emits only the FAIL line in
	// the JSON stream; the compiler error itself goes to stderr.
	text := extractTestOutput(stdout)
	if se := strings.TrimSpace(stderr); se != "" {
		text = strings.TrimSpace(text + "\n" + se)
	}
	text = redact(text)
	msg := "go test failed"
	if strings.TrimSpace(text) != "" {
		msg += ": " + oneLine(truncate(strings.TrimSpace(text), 500))
	} else {
		msg += " (no output — run `go test ./...` manually to see why)"
	}
	return review.Finding{
		Severity:   review.SeverityCritical,
		Category:   "go-test",
		Message:    msg,
		Suggestion: "Run `go test ./...` in the repository and fix the failures.",
		Source:     "static",
	}
}

// extractTestOutput concatenates the Output fields of `go test -json`
// events into plain text. Lines that are not JSON are kept as-is.
func extractTestOutput(jsonOutput string) string {
	var b strings.Builder
	dec := json.NewDecoder(strings.NewReader(jsonOutput))
	for {
		var ev testEvent
		if err := dec.Decode(&ev); err != nil {
			break
		}
		b.WriteString(ev.Output)
	}
	return b.String()
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// oneLine collapses newlines and repeated spaces so a multi-line
// command output fits on one Markdown list line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// RunGoBuild compiles the non-test packages, discarding the output.
// It runs no repository code. go vet reports compile errors only as
// warnings, so without this a broken build would pass the gate when
// tests are not run.
func RunGoBuild(ctx context.Context, root string, redact func(string) string) []review.Finding {
	cmd := exec.CommandContext(ctx, "go", "build", "-o", os.DevNull, "./...")
	cmd.Dir = root
	cmd.Env = append(toolEnv(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	text := redact(strings.TrimSpace(string(out)))
	if len(text) > 500 {
		text = text[:500] + "..."
	}
	return []review.Finding{{
		Severity:   review.SeverityCritical,
		File:       "go.mod",
		Category:   "go-build",
		Message:    "go build failed: " + text,
		Suggestion: "Fix the compile errors (or the missing dependencies).",
		Source:     "go-build",
	}}
}
