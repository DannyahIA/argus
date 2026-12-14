package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DannyahIA/argus/internal/graph"
	"github.com/DannyahIA/argus/internal/review"
)

// Fake secrets are concatenated so the repo does not flag itself.
const fakeKey = "sk-" + "a1B2c3D4e5F6g7H8i9J0k1L2"
const fakePass = "q9Zr7Lm2" + "Xv4Kp8Wd"

func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/f\n\ngo 1.23\n"
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func run(dir string, opts reviewOptions) (*review.Report, string) {
	opts.noLLM = true
	opts.budget = graph.DefaultBudget()
	report := runPhases(dir, dir, opts)
	return report, review.RenderMarkdown(report)
}

func TestUnquotedSecretsAreCritical(t *testing.T) {
	for name, content := range map[string]string{
		".env":   "DB_PASSWORD=" + fakePass + "\n",
		"c.yaml": "db:\n  password: " + fakePass + "\n",
	} {
		report, out := run(repo(t, map[string]string{name: content}), reviewOptions{})
		if !report.HasCritical() || strings.Contains(out, fakePass) {
			t.Errorf("%s: want a masked critical finding, got:\n%s", name, out)
		}
	}
}

func TestPlaceholderSubstringsDoNotHideSecrets(t *testing.T) {
	for _, line := range []string{
		`var db = "postgres://admin:` + `Sup3rTest!9x@prod/db"`,
		`var apiKey = "none7Kq9` + `Zr2Lm4Xv8Wp"`,
		"var k = `-----BEGIN ENCRYPTED " + "PRIVATE KEY-----`",
	} {
		dir := repo(t, map[string]string{"main.go": "package main\n\n" + line + "\n\nfunc main() {}\n"})
		if report, out := run(dir, reviewOptions{}); !report.HasCritical() {
			t.Errorf("missed %q:\n%s", line, out)
		}
	}
}

func TestCompilerErrorsAreRedacted(t *testing.T) {
	for _, src := range []string{
		"var x int = \"" + fakeKey + "\"",
		"var password = \"" + fakePass + "\"\nvar x int = \"" + fakePass + "\"",
	} {
		dir := repo(t, map[string]string{"main.go": "package main\n\n" + src + "\n\nfunc main() {}\n"})
		_, out := run(dir, reviewOptions{runTests: true})
		if strings.Contains(out, fakeKey) || strings.Contains(out, fakePass) {
			t.Errorf("secret leaked:\n%s", out)
		}
	}
}

func TestRepositoryCodeRunsOnlyWithRunTests(t *testing.T) {
	dir := repo(t, map[string]string{
		"main.go": "package main\n\nfunc main() {}\n",
		"main_test.go": `package main

import ("os"; "testing")

func TestX(t *testing.T) { os.WriteFile("ran", []byte(os.Getenv("GEMINI_API_KEY")), 0o600) }
`,
	})
	t.Setenv("GEMINI_API_KEY", "not-for-the-repo")
	marker := filepath.Join(dir, "ran")
	run(dir, reviewOptions{})
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("go test ran without --run-tests")
	}
	run(dir, reviewOptions{runTests: true})
	got, err := os.ReadFile(marker)
	if err != nil || len(got) != 0 {
		t.Fatalf("want test run with scrubbed env, got %q, %v", got, err)
	}
}

func TestLLMFindingsDoNotGate(t *testing.T) {
	r := review.Report{Findings: []review.Finding{{Severity: review.SeverityCritical, Source: "llm"}}}
	if r.HasCritical() {
		t.Fatal("model findings must not fail the build")
	}
}

func TestImpactSeesCallerThroughConstructor(t *testing.T) {
	dir := repo(t, map[string]string{"main.go": `package main

type S struct{}

func New() (*S, error) { return &S{}, nil }
func (s *S) Do()       {}
func (s *S) Other()    {}

type T struct{}

func (t *T) Do() {}

func main() {
	v, _ := New()
	v.Do()
}
`})
	g, err := graph.Build(dir)
	if err != nil {
		t.Fatal(err)
	}
	imp, _, err := g.ImpactOf("S.Do", 1)
	if err != nil || len(imp.Direct) != 1 || imp.Direct[0].Name != "main" {
		t.Fatalf("want main as caller, got %+v, %v", imp, err)
	}
}

func TestSymlinkedRootIsReviewed(t *testing.T) {
	dir := repo(t, map[string]string{".env": "DB_PASSWORD=" + fakePass + "\n"})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	abs, err := resolveRoot(link)
	if err != nil {
		t.Fatal(err)
	}
	if report, out := run(abs, reviewOptions{}); !report.HasCritical() {
		t.Fatalf("linked root reviewed as clean:\n%s", out)
	}
}

func TestBrokenBuildGatesWithoutRunTests(t *testing.T) {
	dir := repo(t, map[string]string{"main.go": "package main\n\nfunc main() { undefined() }\n"})
	if report, out := run(dir, reviewOptions{}); !report.HasCritical() {
		t.Fatalf("broken build passed:\n%s", out)
	}
}

func TestSecretScanCoversEveryTextFile(t *testing.T) {
	for name, content := range map[string]string{
		"Dockerfile": "ENV API_KEY=" + fakePass + "\n",
		".npmrc":     "//registry.npmjs.org/:_authToken=" + fakePass + "\n",
		"main.tf":    "password = \"" + fakePass + "\"\n",
		"app.xml":    "<k>" + fakeKey + "</k>\n",
		"id_rsa":     "-----BEGIN " + "OPENSSH PRIVATE KEY-----\n" + fakePass + "\n",
		"notes.txt":  fakeKey + "\n",
		"big.yaml":   "k: \"" + fakeKey + "\"\n" + strings.Repeat(" ", 300_000),
	} {
		report, out := run(repo(t, map[string]string{name: content}), reviewOptions{})
		if !report.HasCritical() || strings.Contains(out, fakePass) || strings.Contains(out, fakeKey) {
			t.Errorf("%s: want a masked critical finding, got:\n%s", name, out)
		}
	}
}

func TestOversizedFileIsReported(t *testing.T) {
	dir := repo(t, map[string]string{"huge.txt": strings.Repeat("a", 6<<20)})
	if _, out := run(dir, reviewOptions{}); !strings.Contains(out, "secret-scan-skipped") {
		t.Errorf("skipped file not reported:\n%s", out)
	}
}
