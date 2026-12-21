package secrets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseEnvBytes(t *testing.T) {
	raw := strings.Join([]string{
		"",
		"# leading comment",
		"PLAIN=alpha",
		"AMBIGUOUS_INLINE_SPACE=alpha # inline comment",
		"UNQUOTED_HASH=sec#ret#123",
		"AMBIGUOUS_INLINE_TAB=sec#ret\t# tab inline comment",
		"LEADING_HASH=#leading-secret",
		"EMPTY_BEFORE_COMMENT= # empty value",
		`ESCAPED="a\"b\\c\nd\re\tf # keep" # trailing`,
		"export EXPORT_SPACE=\"val#with#hash\" # trailing",
		"export\tEXPORT_TAB='single \\\" # quoted'",
		"MALFORMED_DOUBLE=\"val\"extra",
		"MALFORMED_SINGLE='val'extra",
		"UNTERMINATED_DOUBLE=\"val",
		"EMPTY_VAL=",
		"SPACES =  spaced-value  ",
		"NO_EQUALS_LINE",
	}, "\r\n") + "\r\n"

	got := ParseEnvBytes([]byte(raw))
	cases := map[string]string{
		"PLAIN":         "alpha",
		"UNQUOTED_HASH": "sec#ret#123",
		"LEADING_HASH":  "#leading-secret",
		"ESCAPED":       "a\"b\\c\nd\re\tf # keep",
		"EXPORT_SPACE":  "val#with#hash",
		"EXPORT_TAB":    `single \" # quoted`,
		"SPACES":        "spaced-value",
	}
	for k, want := range cases {
		if got[k] != want {
			t.Fatalf("key %s: got %q want %q", k, got[k], want)
		}
	}
	for _, absent := range []string{
		"EMPTY_VAL",
		"EMPTY_BEFORE_COMMENT",
		"NO_EQUALS_LINE",
		"AMBIGUOUS_INLINE_SPACE",
		"AMBIGUOUS_INLINE_TAB",
		"MALFORMED_DOUBLE",
		"MALFORMED_SINGLE",
		"UNTERMINATED_DOUBLE",
	} {
		if _, ok := got[absent]; ok {
			t.Fatalf("expected %s to be ignored, got %q", absent, got[absent])
		}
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

func TestInsecurePermissionsRefuseLoadAndFailResolve(t *testing.T) {
	dir := t.TempDir()
	wide := filepath.Join(dir, "wide.env")
	strict := filepath.Join(dir, "strict.env")
	if err := os.WriteFile(wide, []byte("WIDE_KEY=wide-secret-val\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strict, []byte("STRICT_KEY=strict-secret-val\n"), 0o600); err != nil {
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
	if loaded := store.LoadedPaths(); len(loaded) != 1 || loaded[0] != strict {
		t.Fatalf("expected only 0600 file in LoadedPaths, got %v", loaded)
	}
	if _, _, _, ok := store.Lookup("WIDE_KEY"); ok {
		t.Fatalf("expected 0644 file values not to be loaded into memory")
	}

	_, err := store.Resolve([]Requirement{{Label: "api_key", Names: []string{"WIDE_KEY"}}})
	if !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions, got %v", err)
	}
	var ipErr *InsecurePermissionsError
	if !errors.As(err, &ipErr) || len(ipErr.Violations) != 1 {
		t.Fatalf("expected *InsecurePermissionsError with 1 violation, got %T (%v)", err, err)
	}
	if strings.Contains(err.Error(), "wide-secret-val") {
		t.Fatalf("error leaked secret value: %v", err)
	}

	envSatisfied := LoadFrom([]string{wide}, func(k string) string {
		if k == "WIDE_KEY" {
			return "env-override-val"
		}
		return ""
	})
	vals, err := envSatisfied.Resolve([]Requirement{{Label: "api_key", Names: []string{"WIDE_KEY"}}})
	if err != nil || vals["api_key"] != "env-override-val" {
		t.Fatalf("expected env-satisfied Resolve to succeed despite wide file on disk, got vals=%v err=%v", vals, err)
	}
}

func TestDefaultCacheDir(t *testing.T) {
	override := filepath.Join(t.TempDir(), "custom-cache")
	t.Setenv("PARANGSAE_CACHE_DIR", override)
	got, err := DefaultCacheDir()
	if err != nil || got != filepath.Clean(override) {
		t.Fatalf("DefaultCacheDir override: got %q err=%v", got, err)
	}

	home := t.TempDir()
	t.Setenv("PARANGSAE_CACHE_DIR", "")
	t.Setenv("HOME", home)
	got, err = DefaultCacheDir()
	if err != nil || got != filepath.Join(home, ".cache", "parangsae") {
		t.Fatalf("DefaultCacheDir home fallback: got %q err=%v", got, err)
	}
}

func TestLoadFromUnattachedFIFONonBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "secrets.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.Chmod(fifo, 0o600); err != nil {
		t.Fatalf("chmod fifo: %v", err)
	}

	type result struct {
		store   *Store
		elapsed time.Duration
	}
	done := make(chan result, 1)
	go func() {
		start := time.Now()
		s := LoadFrom([]string{fifo}, nil)
		done <- result{store: s, elapsed: time.Since(start)}
	}()

	var res result
	select {
	case res = <-done:
	case <-time.After(500 * time.Millisecond):
		if fd, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
		t.Fatalf("LoadFrom blocked >= 500ms on unattached 0600 FIFO")
	}

	if res.elapsed >= 50*time.Millisecond {
		t.Fatalf("expected LoadFrom on unattached FIFO to return in < 50ms, took %v", res.elapsed)
	}
	warns := res.store.PermissionWarnings()
	if len(warns) != 1 || !strings.Contains(warns[0], fifo) || !strings.Contains(warns[0], "not a regular file") {
		t.Fatalf("expected non-regular file permission warning for FIFO, got %v", warns)
	}
	if loaded := res.store.LoadedPaths(); len(loaded) != 0 {
		t.Fatalf("expected 0 loaded paths for FIFO, got %v", loaded)
	}
	_, err := res.store.Resolve([]Requirement{{Label: "api_key", Names: []string{"KIS_APP_KEY"}}})
	if !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions on Resolve after FIFO warning, got %v", err)
	}

	linkPath := filepath.Join(dir, "symlink.env")
	if err := os.Symlink(fifo, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	linkDone := make(chan result, 1)
	go func() {
		start := time.Now()
		s := LoadFrom([]string{linkPath}, nil)
		linkDone <- result{store: s, elapsed: time.Since(start)}
	}()
	select {
	case res = <-linkDone:
	case <-time.After(500 * time.Millisecond):
		if fd, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
		t.Fatalf("LoadFrom blocked >= 500ms on symlink to unattached 0600 FIFO")
	}
	if res.elapsed >= 50*time.Millisecond {
		t.Fatalf("expected LoadFrom on symlink to FIFO to return in < 50ms, took %v", res.elapsed)
	}
	if warns := res.store.PermissionWarnings(); len(warns) != 1 || !strings.Contains(warns[0], "not a regular file") {
		t.Fatalf("expected non-regular file warning for symlink to FIFO, got %v", warns)
	}
}
