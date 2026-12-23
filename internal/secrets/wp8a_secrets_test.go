package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWP8aSecretsFileOverrideReplacesHomeDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	override := filepath.Join(t.TempDir(), "override.env")
	t.Setenv("PARANGSAE_SECRETS_FILE", override)
	got := DefaultPaths()
	if len(got) != 1 || got[0] != filepath.Clean(override) {
		t.Fatalf("PARANGSAE_SECRETS_FILE must replace the home secrets file, got %v", got)
	}

	t.Setenv("PARANGSAE_SECRETS_FILE", "")
	got = DefaultPaths()
	want := filepath.Join(home, ".config", "parangsae", "secrets.env")
	if len(got) != 1 || got[0] != want {
		t.Fatalf("expected only the home secrets file without override, got %v", got)
	}
}

func TestWP8aSecretsLoadWithOverrideNeverReadsHomeFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeFile := filepath.Join(home, ".config", "parangsae", "secrets.env")
	if err := os.MkdirAll(filepath.Dir(homeFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeFile, []byte("WP8A_HOME_ONLY=home-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PARANGSAE_SECRETS_FILE", filepath.Join(t.TempDir(), "missing.env"))
	store := Load()
	if res, ok := store.Lookup("WP8A_HOME_ONLY"); ok {
		t.Fatalf("override store read the home secrets file (source %s)", res.Source)
	}
	for _, p := range store.SearchedPaths() {
		if p == homeFile {
			t.Fatalf("override store searched the home secrets file: %v", store.SearchedPaths())
		}
	}
}

func TestWP8aLookupPrefersHigherPriorityNameOverEnvSource(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(p, []byte("WP8A_SPECIFIC=file-specific\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"WP8A_GENERIC": "env-generic"}
	store := LoadFrom([]string{p}, func(k string) string { return env[k] })
	res, ok := store.Lookup("WP8A_SPECIFIC", "WP8A_GENERIC")
	if !ok || res.Value != "file-specific" || res.Name != "WP8A_SPECIFIC" || res.Source != p {
		t.Fatalf("name priority must win before source priority: v=%q name=%q src=%q ok=%v", res.Value, res.Name, res.Source, ok)
	}

	env["WP8A_SPECIFIC"] = "env-specific"
	res, ok = store.Lookup("WP8A_SPECIFIC", "WP8A_GENERIC")
	if !ok || res.Value != "env-specific" || res.Name != "WP8A_SPECIFIC" || res.Source != "env" {
		t.Fatalf("env must win over file for the same name: v=%q name=%q src=%q ok=%v", res.Value, res.Name, res.Source, ok)
	}
}

func wp8aSets() []CredentialSet {
	set := func(prefix string) CredentialSet {
		return CredentialSet{
			Name: prefix,
			Required: []Requirement{
				{Label: "key", Names: []string{prefix + "_KEY"}},
				{Label: "account", Names: []string{prefix + "_ACCOUNT"}},
			},
			Optional: []Requirement{{Label: "code", Names: []string{prefix + "_CODE"}}},
		}
	}
	return []CredentialSet{set("WP8A_MODE"), set("WP8A_GENERIC")}
}

func wp8aSetStore(t *testing.T, fileBody string, env map[string]string) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(p, []byte(fileBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadFrom([]string{p}, func(k string) string { return env[k] }), p
}

func TestWP8aResolveSetTakesWholeSetFromOneSource(t *testing.T) {
	store, p := wp8aSetStore(t, "WP8A_MODE_KEY=file-mode-key\nWP8A_MODE_ACCOUNT=file-mode-acct\n", map[string]string{"WP8A_GENERIC_KEY": "env-generic-key", "WP8A_GENERIC_ACCOUNT": "env-generic-acct"})
	got, err := store.ResolveSet(wp8aSets())
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "WP8A_MODE" || got.Source != p || got.Values["key"] != "file-mode-key" || got.Values["account"] != "file-mode-acct" || got.Names["key"] != "WP8A_MODE_KEY" {
		t.Fatalf("mode set must win as a whole over a complete generic env set: %+v", got.Names)
	}
	st := store.InspectSet(wp8aSets())
	if len(st) != 2 || !st[0].Present || st[0].MatchedName != "WP8A_MODE_KEY" || st[0].Source != p || strings.Join(st[0].Accepted, "|") != "WP8A_MODE_KEY|WP8A_GENERIC_KEY" {
		t.Fatalf("unexpected InspectSet: %+v", st)
	}

	store, _ = wp8aSetStore(t, "WP8A_MODE_KEY=file-mode-key\nWP8A_MODE_ACCOUNT=file-mode-acct\n", map[string]string{"WP8A_MODE_KEY": "env-mode-key", "WP8A_MODE_ACCOUNT": "env-mode-acct"})
	got, err = store.ResolveSet(wp8aSets())
	if err != nil || got.Source != "env" || got.Values["key"] != "env-mode-key" || got.Values["account"] != "env-mode-acct" {
		t.Fatalf("env must override the file for the same complete set: %+v err=%v", got.Names, err)
	}
}

func TestWP8aResolveSetRejectsPartialSetsInsteadOfMixing(t *testing.T) {
	cases := []struct {
		name string
		file string
		env  map[string]string
	}{
		{"mode_key_with_generic_account", "WP8A_MODE_KEY=mode-key-value\nWP8A_GENERIC_ACCOUNT=generic-acct-value\n", nil},
		{"env_partial_over_complete_file", "WP8A_MODE_KEY=mode-key-value\nWP8A_MODE_ACCOUNT=mode-acct-value\n", map[string]string{"WP8A_MODE_KEY": "env-key-value"}},
		{"env_optional_only_over_complete_file", "WP8A_MODE_KEY=mode-key-value\nWP8A_MODE_ACCOUNT=mode-acct-value\n", map[string]string{"WP8A_MODE_CODE": "22"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := wp8aSetStore(t, tc.file, tc.env)
			_, err := store.ResolveSet(wp8aSets())
			var inc *incompleteSetError
			if !errors.As(err, &inc) || !errors.Is(err, ErrIncompleteCredentialSet) || inc.Set != "WP8A_MODE" {
				t.Fatalf("expected incompleteSetError for WP8A_MODE, got %T %v", err, err)
			}
			for _, v := range []string{"mode-key-value", "generic-acct-value", "mode-acct-value", "env-key-value"} {
				if strings.Contains(err.Error(), v) {
					t.Fatalf("error leaked value %q: %v", v, err)
				}
			}
		})
	}
}

func TestWP8aResolveSetMissingAndInsecureFiles(t *testing.T) {
	store := LoadFrom([]string{filepath.Join(t.TempDir(), "missing.env")}, nil)
	_, err := store.ResolveSet(wp8aSets())
	var miss *MissingError
	if !errors.As(err, &miss) || !strings.Contains(err.Error(), "WP8A_MODE_KEY|WP8A_GENERIC_KEY") {
		t.Fatalf("expected MissingError listing names across sets, got %v", err)
	}

	dir := t.TempDir()
	wide := filepath.Join(dir, "wide.env")
	if err := os.WriteFile(wide, []byte("WP8A_MODE_KEY=k\nWP8A_MODE_ACCOUNT=a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	strict := filepath.Join(dir, "strict.env")
	if err := os.WriteFile(strict, []byte("WP8A_GENERIC_KEY=k\nWP8A_GENERIC_ACCOUNT=a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store = LoadFrom([]string{wide, strict}, nil)
	if _, err := store.ResolveSet(wp8aSets()); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("file-sourced set with a skipped insecure file must fail closed, got %v", err)
	}
	store = LoadFrom([]string{wide}, func(k string) string {
		return map[string]string{"WP8A_MODE_KEY": "k", "WP8A_MODE_ACCOUNT": "a"}[k]
	})
	if got, err := store.ResolveSet(wp8aSets()); err != nil || got.Source != "env" {
		t.Fatalf("complete env set must resolve despite an insecure file: %+v err=%v", got, err)
	}
}
