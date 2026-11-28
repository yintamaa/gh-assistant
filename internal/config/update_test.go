package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateChecksVersionAndValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	initial := `{"agents":{"triage":"codex:fast"},"profiles":{"demo":{"upstream":"example/demo","claim":{"mode":"comment","template":"Claim: {{.Summary}}"}}}}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	_, v, err := ReadVersion(path)
	if err != nil || v == "" {
		t.Fatalf("version %q %v", v, err)
	}
	paths, verify, tmpl := []string{"src/", " "}, []string{"make test\nrm -rf /", "go vet ./..."}, "Claim: {{.Summary}}\nPlan: {{.Plan}}"
	v2, err := Update(path, v, func(c *Config) error {
		c.Gates = map[string]string{"submit": "auto"}
		return EditProfile(c, "demo", ProfileEdit{ScanPaths: &paths, Verify: &verify, ClaimTemplate: &tmpl})
	})
	if err != nil || v2 == v {
		t.Fatalf("update: %q %v", v2, err)
	}
	l, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p := l.Profiles["demo"]
	if strings.Join(p.Scan.Paths, ",") != "src/" || strings.Join(p.Verify, "|") != "make test|go vet ./..." || p.Claim.Template != tmpl || p.Claim.Mode != "comment" {
		t.Fatalf("profile %+v", p)
	}
	if l.Config.Agents["triage"] != "codex:fast" || l.GateFor("submit") != "auto" {
		t.Fatalf("other settings lost: %+v", l.Config)
	}
	// A stale version is refused and nothing is written.
	if _, err := Update(path, v, func(c *Config) error { c.Gates = nil; return nil }); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale version: %v", err)
	}
	// An invalid result is refused.
	bad := "Claim: {{.Summary"
	if _, err := Update(path, v2, func(c *Config) error {
		return EditProfile(c, "demo", ProfileEdit{ClaimTemplate: &bad})
	}); err == nil || !strings.Contains(err.Error(), "claim.template") {
		t.Fatalf("invalid template: %v", err)
	}
	if _, cur, _ := ReadVersion(path); cur != v2 {
		t.Fatal("a refused update changed the file")
	}
}
