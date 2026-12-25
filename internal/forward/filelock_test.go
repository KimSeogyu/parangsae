package forward

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestFileLockAdmitsOneHolderUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "account.json.lock")
	held, err := AcquireFileLock(path, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireFileLock(path, 0o755); !errors.Is(err, ErrFileLocked) {
		t.Fatalf("second holder must be refused with ErrFileLocked, got %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	next, err := AcquireFileLock(path, 0o755)
	if err != nil {
		t.Fatalf("a released lock must be free again: %v", err)
	}
	if err := next.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestFileLockReportsAnUnusablePathAsItsOwnError(t *testing.T) {
	dir := t.TempDir()
	if _, err := AcquireFileLock(dir, 0o755); err == nil || errors.Is(err, ErrFileLocked) {
		t.Fatalf("a directory is not a held lock, got %v", err)
	}
}
