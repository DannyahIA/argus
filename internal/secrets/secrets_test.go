package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake credentials are assembled by concatenation so this test file
// itself never contains a literal secret for the scanner to find
// when Argus reviews its own repository.
var (
	fakeAPIKey      = "sk-" + "a1B2c3D4e5F6g7H8i9J0k1L2"
	fakeGitHub      = "ghp_" + strings.Repeat("Ab1", 12)
	fakeAWS         = "AKIA" + "IOSFODNN7ZZZZZZZ"
	fakeSlack       = "xoxb-" + "9876543210-Zx9Qw8Er7T"
	fakeJWT         = "eyJ" + "hbGciOiJIUzI1NiJ9" + ".eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" + "." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV"
	fakeHighEntropy = "X9$kQ2!mZ8#pL4" + "wR7&"
	fakeConnPass    = "s3cr3t" + "Passw0rdValue"
)

func kinds(matches []Match) []string {
	var out []string
	for _, m := range matches {
		out = append(out, m.Kind)
	}
	return out
}

func TestFindKnownFormats(t *testing.T) {
	content := []byte(strings.Join([]string{
		`key := "` + fakeAPIKey + `"`,
		`token := "` + fakeGitHub + `"`,
		`aws := "` + fakeAWS + `"`,
		`slack := "` + fakeSlack + `"`,
		`jwt := "` + fakeJWT + `"`,
	}, "\n"))
	matches := Find(content)
	if len(matches) != 5 {
		t.Fatalf("expected 5 matches, got %d: %v", len(matches), kinds(matches))
	}
	for i, want := range []string{"api-key", "github-token", "aws-access-key", "slack-token", "jwt"} {
		if matches[i].Kind != want {
			t.Errorf("match %d kind = %s, want %s", i, matches[i].Kind, want)
		}
		if matches[i].Line != i+1 {
			t.Errorf("match %d line = %d, want %d", i, matches[i].Line, i+1)
		}
	}
}

func TestFindPrivateKeyAndConnectionString(t *testing.T) {
	header := "-----BEGIN " + "RSA PRIVATE KEY-----"
	content := []byte(header + "\nMIIfakebody\n-----END " + "RSA PRIVATE KEY-----\n" +
		`db := "postgres://app:` + fakeConnPass + `@db.internal:5432/app"`)
	matches := Find(content)
	if len(matches) != 2 {
		t.Fatalf("expected 2 matches, got %v", kinds(matches))
	}
	if matches[0].Kind != "private-key" || matches[1].Kind != "connection-string" {
		t.Fatalf("unexpected kinds %v", kinds(matches))
	}
	if matches[1].Value != fakeConnPass {
		t.Errorf("connection-string value should be only the password")
	}
}

func TestFindSuspiciousAssignmentEntropyGate(t *testing.T) {
	content := []byte(`password := "` + fakeHighEntropy + `"` + "\n" +
		`apiKey := "correcthorsebatterystaple"` + "\n" +
		`token := "short"`)
	matches := Find(content)
	if len(matches) != 1 || matches[0].Kind != "hardcoded-secret" {
		t.Fatalf("expected one hardcoded-secret, got %v", kinds(matches))
	}
}

func TestFindIgnoresDummiesAndEnvLookups(t *testing.T) {
	content := []byte(strings.Join([]string{
		`apiKey := "your-api-key-here-123456"`,
		`password := "changeme-please-now"`,
		`secret := os.Getenv("APP_SECRET")`,
		`token := "test-token-0000000000"`,
		`auth := ""`,
		`credential := "example-credential-value"`,
		`// docs mention sk- and ghp_ prefixes without real values`,
	}, "\n"))
	if matches := Find(content); len(matches) != 0 {
		t.Fatalf("expected no matches, got %v", kinds(matches))
	}
}

func TestMaskRedactsValues(t *testing.T) {
	content := `key := "` + fakeAPIKey + `"` + "\n" +
		`db := "postgres://app:` + fakeConnPass + `@db.internal/app"` + "\n" +
		"-----BEGIN " + "PRIVATE KEY-----\nMIIfakebodyline\n-----END " + "PRIVATE KEY-----\n"
	masked := Mask(content)
	for _, leaked := range []string{fakeAPIKey, fakeConnPass, "MIIfakebodyline"} {
		if strings.Contains(masked, leaked) {
			t.Errorf("masked output still contains secret material:\n%s", masked)
		}
	}
	for _, want := range []string{"[REDACTED:api-key]", "[REDACTED:connection-string]", "[REDACTED:private-key]"} {
		if !strings.Contains(masked, want) {
			t.Errorf("masked output missing %s:\n%s", want, masked)
		}
	}
	if !strings.Contains(masked, "postgres://app:[REDACTED:connection-string]@db.internal/app") {
		t.Errorf("connection string should keep its shape, got:\n%s", masked)
	}
}

func TestScanContentNeverPrintsValue(t *testing.T) {
	findings := ScanContent("config.go", []byte(`key := "`+fakeAPIKey+`"`))
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %d", len(findings))
	}
	f := findings[0]
	if strings.Contains(f.Message, fakeAPIKey) || strings.Contains(f.Suggestion, fakeAPIKey) {
		t.Errorf("finding leaks the secret value: %+v", f)
	}
	if f.Category != "secret" || f.Line != 1 {
		t.Errorf("unexpected finding %+v", f)
	}
}

func TestScanTreeCoversEnvAndConfig(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".env":         "API_KEY=" + fakeAPIKey + "\n",
		".env.example": "API_KEY=your-api-key-here\n",
		"config.yaml":  "token: " + fakeGitHub + "\n",
		"main.go":      "package main\n", // clean code yields nothing
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	findings, _ := ScanTree(root)
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings (.env + yaml), got %d: %+v", len(findings), findings)
	}
}

// B1: nested BEGIN PRIVATE KEY headers used to panic Mask.
func TestMaskNestedPrivateKeyHeaders(t *testing.T) {
	begin := "-----BEGIN " + "PRIVATE KEY-----"
	end := "-----END " + "PRIVATE KEY-----"
	cases := map[string]string{
		"nested":     begin + "\n" + begin + "\nMIIfakebody\n" + end + "\n" + end + "\n",
		"sequential": begin + "\nMIIone\n" + end + "\n" + begin + "\nMIItwo\n" + end + "\n",
		"no end":     begin + "\n" + begin + "\nMIIfakebody\n",
	}
	for name, content := range cases {
		masked := Mask(content) // must not panic
		for _, leaked := range []string{"MIIfakebody", "MIIone", "MIItwo"} {
			if strings.Contains(masked, leaked) {
				t.Errorf("%s: masked output leaks key body:\n%s", name, masked)
			}
		}
		if !strings.Contains(masked, "[REDACTED:private-key]") {
			t.Errorf("%s: masked output missing redaction:\n%s", name, masked)
		}
	}
}

// A1: a connection-string password containing "@" must be masked
// in full, not just up to the first "@".
func TestConnectionStringPasswordWithAtSign(t *testing.T) {
	pass := "pa55" + "@w0rd" + "Value9"
	content := `db := "postgres://app:` + pass + `@db.internal:5432/app"`
	matches := Find([]byte(content))
	if len(matches) != 1 || matches[0].Kind != "connection-string" {
		t.Fatalf("expected one connection-string match, got %v", kinds(matches))
	}
	if matches[0].Value != pass {
		t.Errorf("password captured = %q, want the full password", matches[0].Value)
	}
	masked := Mask(content)
	if strings.Contains(masked, "w0rd") || strings.Contains(masked, pass) {
		t.Errorf("masked output leaks part of the password:\n%s", masked)
	}
	if !strings.Contains(masked, "postgres://app:[REDACTED:connection-string]@db.internal:5432/app") {
		t.Errorf("masked output lost the URL shape:\n%s", masked)
	}
	// Empty user (redis style) is detected too.
	redis := `cache := "redis://:` + fakeConnPass + `@cache.internal:6379/0"`
	if m := Find([]byte(redis)); len(m) != 1 || m[0].Value != fakeConnPass {
		t.Errorf("empty-user connection string not detected: %v", kinds(m))
	}
}

// A7: names merely containing a keyword ("author" contains "auth")
// and hash-valued names must not be critical findings, while real
// credential names still fire.
func TestSuspiciousNameSegmentBoundaries(t *testing.T) {
	bcrypt := "$2a$10$" + "N9qo8uLOickgx2ZMRZoMye" + "IjZAgcfl7p92ldGxad68LJZdL17lhWy"
	quiet := []string{
		`author := "` + fakeHighEntropy + `"`,
		`authority := "` + fakeHighEntropy + `"`,
		`passwordHash := "` + bcrypt + `"`,
		`password_hash := "` + fakeHighEntropy + `"`,
		`tokenDigest := "` + fakeHighEntropy + `"`,
		`storedPassword := "` + bcrypt + `"`,
	}
	for _, line := range quiet {
		if m := Find([]byte(line)); len(m) != 0 {
			t.Errorf("expected no finding for %s, got %v", line, kinds(m))
		}
	}
	loud := []string{
		`authToken := "` + fakeHighEntropy + `"`,
		`db_password := "` + fakeHighEntropy + `"`,
		`apiKey := "` + fakeHighEntropy + `"`,
		`mySecret := "` + fakeHighEntropy + `"`,
		`"api_key": "` + fakeHighEntropy + `"`,
	}
	for _, line := range loud {
		if m := Find([]byte(line)); len(m) != 1 {
			t.Errorf("expected one finding for %s, got %v", line, kinds(m))
		}
	}
	// Unquoted config lines follow the same rule.
	if m := find([]byte("author: "+fakeHighEntropy+"\n"), true); len(m) != 0 {
		t.Errorf("unquoted author fired: %v", kinds(m))
	}
	if m := find([]byte("API_KEY="+"X9kQ2mZ8pL4wR7vN3"+"\n"), true); len(m) != 1 {
		t.Errorf("unquoted API_KEY did not fire: %v", kinds(m))
	}
}

// B2: a symlinked config file must not be read out of the tree.
func TestScanTreeSkipsSymlinkedConfig(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "real.env")
	if err := os.WriteFile(secret, []byte("API_KEY="+fakeAPIKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Symlink(secret, filepath.Join(root, ".env")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if findings, _ := ScanTree(root); len(findings) != 0 {
		t.Fatalf("symlinked .env was scanned: %+v", findings)
	}
	if _, contents := ScanTree(root); len(contents) != 0 {
		t.Fatalf("symlinked file was read into the redactor: %d blobs", len(contents))
	}
}
