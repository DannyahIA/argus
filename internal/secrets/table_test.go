package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake values are concatenated so the repo does not flag itself.
const fake = "q9Zr7Lm2" + "Xv4Kp8Wd"

func TestAssignmentNames(t *testing.T) {
	loud := []string{
		"PGPASSWORD", "DBPASSWORD", "dbpassword", "MYSQL_PWD", "clientsecret",
		"authtoken", "accesstoken", "AWS_SECRET_ACCESS_KEY", "secretaccesskey",
		"apiKey", "API_KEY", "myapikey", "db_password", "authToken", "auth",
	}
	quiet := []string{"author", "authority", "passwordHash", "token_digest", "tokenizer", "keyboard"}
	for _, name := range loud {
		if len(ScanContent(".env", []byte(name+"="+fake))) != 1 {
			t.Errorf("%s: want a finding", name)
		}
	}
	for _, name := range quiet {
		if len(ScanContent(".env", []byte(name+"="+fake))) != 0 {
			t.Errorf("%s: want no finding", name)
		}
	}
}

func TestLocationsAreNotSecrets(t *testing.T) {
	for _, line := range []string{
		"TOKEN_URL=https://login.acme.io/oauth2/token",
		`authDomain: "meuapp-12ab.firebaseapp.com"`,
		`callback: "http://localhost:8080?owner=dan@acme.io"`,
		`u: "https://api.acme.io:443?q=a@b.co"`,
	} {
		if got := ScanContent("c.yaml", []byte(line)); len(got) != 0 {
			t.Errorf("%s: unexpected %v", line, got)
		}
	}
	if len(ScanContent(".env", []byte("SECRET_URL="+fake))) != 1 {
		t.Error("a random value in a *_URL name is still a secret")
	}
}

func TestMaskLoneHeaderKeepsTheFile(t *testing.T) {
	header := "-----BEGIN " + "PRIVATE KEY-----"
	code := "x := \"" + header + "\"\nfunc keep() {}\n"
	if !strings.Contains(Mask(code), "func keep") {
		t.Error("closed literal must not drop the rest of the file")
	}
	if strings.Contains(Mask(header+"\n"+fake+"\n"), fake) {
		t.Error("truncated key body leaked")
	}
}

func TestUTF16IsScanned(t *testing.T) {
	text := "API_KEY=" + fake + "\n"
	for _, big := range []bool{false, true} {
		data := []byte{0xFF, 0xFE}
		if big {
			data = []byte{0xFE, 0xFF}
		}
		for _, r := range text {
			if big {
				data = append(data, 0, byte(r))
			} else {
				data = append(data, byte(r), 0)
			}
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if found, _ := ScanTree(dir); len(found) != 1 {
			t.Errorf("bigEndian=%v: got %d findings", big, len(found))
		}
	}
}
