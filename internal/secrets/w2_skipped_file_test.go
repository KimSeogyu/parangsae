package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestW2UnreadableSecretsFileIsNotReportedAsMissing(t *testing.T) {
	dir := t.TempDir()
	denied := filepath.Join(dir, "denied.env")
	if err := os.WriteFile(denied, []byte("W2_KEY=file-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(denied, 0o000); err != nil {
		t.Fatal(err)
	}
	notDir := filepath.Join(dir, "plain")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reqs := []Requirement{{Label: "key", Names: []string{"W2_KEY"}}}
	for name, path := range map[string]string{"open_denied": denied, "lstat_failed": filepath.Join(notDir, "secrets.env")} {
		t.Run(name, func(t *testing.T) {
			store := LoadFrom([]string{path}, nil)
			if warns := store.PermissionWarnings(); len(warns) != 1 || !strings.Contains(warns[0], path) {
				t.Fatalf("an unreadable secrets file must be recorded once with its path, got %v", warns)
			}
			if _, err := store.Resolve(reqs); !errors.Is(err, ErrInsecurePermissions) {
				t.Fatalf("Resolve must report the unreadable file instead of a missing credential, got %v", err)
			}
		})
	}

	store := LoadFrom([]string{filepath.Join(dir, "absent.env")}, nil)
	if warns := store.PermissionWarnings(); len(warns) != 0 {
		t.Fatalf("an absent file is not a permission problem, got %v", warns)
	}
	var miss *MissingError
	if _, err := store.Resolve(reqs); !errors.As(err, &miss) {
		t.Fatalf("an absent file must stay a MissingError, got %v", err)
	}
}

func TestW2LowerPrioritySetIsRefusedWhileASecretsFileIsSkipped(t *testing.T) {
	generic := map[string]string{"WP8A_GENERIC_KEY": "env-key", "WP8A_GENERIC_ACCOUNT": "env-acct"}
	for _, perm := range []os.FileMode{0o644, 0o000} {
		t.Run(perm.String(), func(t *testing.T) {
			_, path := wp8aSetStore(t, "WP8A_MODE_KEY=file-key\nWP8A_MODE_ACCOUNT=file-acct\n", nil)
			if err := os.Chmod(path, perm); err != nil {
				t.Fatal(err)
			}
			got, err := LoadFrom([]string{path}, func(k string) string { return generic[k] }).ResolveSet(wp8aSets())
			if !errors.Is(err, ErrInsecurePermissions) {
				t.Fatalf("set %s from %s was selected although the skipped file may hold a higher-priority set: err=%v", got.Name, got.Source, err)
			}
		})
	}
}
