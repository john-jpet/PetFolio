package llm

import (
	"strings"
	"testing"
)

// Path exclusion keeps .env and key files out of the index; this catches
// secrets committed into ordinary source, which exclusion cannot (spec §29.5).
func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{"github pat", `token := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"`, "ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		{"fine-grained pat", `const t = "github_pat_11ABCDEFG0abcdefghijklmnop"`, "github_pat_11ABCDEFG0abcdefghijklmnop"},
		{"anthropic key", `key = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"`, "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"},
		{"aws access key", `AWS_KEY = AKIAIOSFODNN7EXAMPLE`, "AKIAIOSFODNN7EXAMPLE"},
		{"private key header", "-----BEGIN RSA PRIVATE KEY-----\nMIIEow==", "-----BEGIN RSA PRIVATE KEY-----"},
		{"assigned password", `password: "hunter2hunter2"`, "hunter2hunter2"},
		{"assigned api key", `api_key = "abcd1234efgh5678"`, "abcd1234efgh5678"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, n := RedactSecrets(tc.input)
			if n == 0 {
				t.Fatalf("no redaction applied to %q", tc.input)
			}
			if strings.Contains(out, tc.secret) {
				t.Errorf("secret survived redaction: %q", out)
			}
			if !strings.Contains(out, RedactionPlaceholder) {
				t.Errorf("expected placeholder in %q", out)
			}
		})
	}
}

// Over-redaction would gut the evidence, so ordinary code must pass through.
func TestRedactLeavesOrdinaryCodeAlone(t *testing.T) {
	code := `func (d *DB) recover() error {
	entries, err := wal.Replay(d.fs, d.dir)
	if err != nil {
		return fmt.Errorf("replaying wal: %w", err)
	}
	return d.applyEntries(entries)
}`
	out, n := RedactSecrets(code)
	if n != 0 {
		t.Errorf("redacted %d spans in ordinary code:\n%s", n, out)
	}
	if out != code {
		t.Error("ordinary code was modified by redaction")
	}
}

func TestRedactEvidenceInPlace(t *testing.T) {
	items := []EvidenceItem{
		{ID: "a", Excerpt: `token := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"`},
		{ID: "b", Excerpt: "func Replay() error { return nil }"},
	}

	n := RedactEvidence(items)
	if n == 0 {
		t.Fatal("expected at least one redaction")
	}
	if strings.Contains(items[0].Excerpt, "ghp_") {
		t.Errorf("secret survived in evidence: %q", items[0].Excerpt)
	}
	if items[1].Excerpt != "func Replay() error { return nil }" {
		t.Errorf("clean evidence was altered: %q", items[1].Excerpt)
	}
}

func TestRedactJWT(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	out, n := RedactSecrets("const auth = \"" + jwt + "\"")
	if n == 0 || strings.Contains(out, jwt) {
		t.Errorf("JWT was not redacted: %q", out)
	}
}
