package secrets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEnvBytes(t *testing.T) {
	raw := strings.Join([]string{
		"",
		"# leading comment",
		"PLAIN=alpha # inline comment",
		"export EXPORT_SPACE=\"val#with#hash\" # trailing",
		"export\tEXPORT_TAB='single # quoted'",
		"EMPTY_VAL=",
		"SPACES =  spaced-value  ",
		"NO_EQUALS_LINE",
	}, "\r\n") + "\r\n"

	got := ParseEnvBytes([]byte(raw))
	cases := map[string]string{
		"PLAIN":        "alpha",
		"EXPORT_SPACE": "val#with#hash",
		"EXPORT_TAB":   "single # quoted",
		"SPACES":       "spaced-value",
	}
	for k, want := range cases {
		if got[k] != want {
			t.Fatalf("key %s: got %q want %q", k, got[k], want)
		}
	}
	if _, ok := got["EMPTY_VAL"]; ok {
		t.Fatalf("expected EMPTY_VAL to be ignored")
	}
	if _, ok := got["NO_EQUALS_LINE"]; ok {
		t.Fatalf("expected NO_EQUALS_LINE to be ignored")
	}
}

func TestLoadFromPrecedenceAndNoLeak(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.env")
	second := filepath.Join(dir, "second.env")
	missingFile := filepath.Join(dir, "missing.env")
	if err := os.WriteFile(first, []byte("SECRET_A=from-first\nSECRET_B=top-secret-b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("SECRET_A=from-second\nSECRET_C=from-second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envMap := map[string]string{
		"SECRET_A": "from-env",
	}
	store := LoadFrom([]string{missingFile, first, second}, func(k string) string {
		return envMap[k]
	})

	if v, matched, src, ok := store.Lookup("SECRET_A"); !ok || v != "from-env" || matched != "SECRET_A" || src != "env" {
		t.Fatalf("env precedence failed: v=%q matched=%q src=%q ok=%v", v, matched, src, ok)
	}
	if v, _, src, ok := store.Lookup("SECRET_B"); !ok || v != "top-secret-b" || src != first {
		t.Fatalf("first file precedence failed: v=%q src=%q ok=%v", v, src, ok)
	}
	if v, _, src, ok := store.Lookup("SECRET_C"); !ok || v != "from-second" || src != second {
		t.Fatalf("second file fallback failed: v=%q src=%q ok=%v", v, src, ok)
	}
	if got := store.LoadedPaths(); len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("unexpected LoadedPaths: %v", got)
	}

	reqs := []Requirement{
		{Label: "present_b", Names: []string{"SECRET_B"}},
		{Label: "missing_d", Names: []string{"SECRET_D", "SECRET_D_ALT"}},
	}
	statuses := store.Inspect(reqs)
	rawJSON, err := json.Marshal(statuses)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "top-secret-b") {
		t.Fatalf("Inspect JSON leaked secret value")
	}

	_, err = store.Resolve(reqs)
	var mErr *MissingError
	if !errors.As(err, &mErr) {
		t.Fatalf("expected *MissingError, got %T (%v)", err, err)
	}
	if strings.Contains(err.Error(), "top-secret-b") {
		t.Fatalf("MissingError leaked secret value")
	}
	if !strings.Contains(err.Error(), "SECRET_D|SECRET_D_ALT") {
		t.Fatalf("MissingError missing accepted names: %s", err.Error())
	}
}

func TestPermissionWarnings(t *testing.T) {
	dir := t.TempDir()
	wide := filepath.Join(dir, "wide.env")
	strict := filepath.Join(dir, "strict.env")
	if err := os.WriteFile(wide, []byte("K=V\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strict, []byte("K=V\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strict, 0o600); err != nil {
		t.Fatal(err)
	}
	store := LoadFrom([]string{wide, strict}, nil)
	warns := store.PermissionWarnings()
	if len(warns) != 1 || !strings.Contains(warns[0], wide) || !strings.Contains(warns[0], "0644") {
		t.Fatalf("unexpected permission warnings: %v", warns)
	}
}
