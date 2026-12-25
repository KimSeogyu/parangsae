package forward

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const maxJSONLLineBytes = 4 * 1024 * 1024

var (
	ErrCorruptLedger          = errors.New("forward: corrupt ledger line")
	ErrHashMismatch           = errors.New("forward: sha256 mismatch")
	ErrEmptyHypothesis        = errors.New("forward: hypothesis id required")
	ErrMissingPrereg          = errors.New("forward: preregistration sha256 required for holdout")
	ErrMissingHoldoutManifest = errors.New("forward: holdout_manifest_sha256 required for holdout trial")
	ErrInvalidEntry           = errors.New("forward: invalid record fields")
	ErrHoldoutAlreadyUsed     = errors.New("forward: holdout already unlocked for hypothesis, prereg, or window")
	ErrTrialChainBroken       = errors.New("forward: trial log hash chain broken")
	ErrInvalidHoldoutResult   = errors.New("forward: holdout result does not close an open holdout unlock")
	errNamesDirectory         = errors.New("forward: path names a directory, not a file")
)

func flockFile(f *os.File, how int) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var flockErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			flockErr = syscall.Flock(int(fd), how)
			if !errors.Is(flockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	return flockErr
}

func requireFileName(path string) error {
	if _, name := filepath.Split(path); name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: %q", errNamesDirectory, path)
	}
	return nil
}

func stageBeside(path string, data []byte, filePerm, dirPerm os.FileMode) (string, error) {
	if err := requireFileName(path); err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return "", fmt.Errorf("atomic mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", fmt.Errorf("atomic create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return "", fmt.Errorf("atomic write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("atomic sync: %w", err)
	}
	if err := tmp.Chmod(filePerm); err != nil {
		cleanup()
		return "", fmt.Errorf("atomic chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("atomic close: %w", err)
	}
	return tmpName, nil
}

func WriteFileAtomic(path string, data []byte, filePerm, dirPerm os.FileMode) error {
	tmpName, err := stageBeside(path, data, filePerm, dirPerm)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("atomic rename: %w", err)
	}
	if err := SyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("atomic sync dir: %w", err)
	}
	return nil
}

func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func checkTailAndRewind(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if size > 0 {
		var tail [1]byte
		if _, err := f.ReadAt(tail[:], size-1); err != nil {
			return 0, err
		}
		if tail[0] != '\n' {
			return 0, fmt.Errorf("%w: missing trailing newline", ErrCorruptLedger)
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	return size, nil
}

func appendLineLocked(f *os.File, dir string, prevSize int64, b []byte) error {
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if n, err := f.Write(b); err != nil {
		if n > 0 {
			_ = f.Truncate(prevSize)
		}
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if prevSize == 0 {
		if err := SyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

type lockedAppendFile struct {
	file   *os.File
	dir    string
	unlock func() error
}

func openLockedAppendFile(path string, dirPerm os.FileMode) (lockedAppendFile, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return lockedAppendFile{}, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return lockedAppendFile{}, err
	}
	if err := flockFile(f, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return lockedAppendFile{}, err
	}
	unlockAndClose := func() error {
		uErr := flockFile(f, syscall.LOCK_UN)
		cErr := f.Close()
		if uErr != nil {
			return uErr
		}
		return cErr
	}
	return lockedAppendFile{file: f, dir: dir, unlock: unlockAndClose}, nil
}

func marshalJSONLLine(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if len(b) > maxJSONLLineBytes {
		return nil, ErrInvalidEntry
	}
	return b, nil
}

func readSharedLocked[T any](path string, read func(*os.File) (T, int64, error)) (T, error) {
	var none T
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return none, nil
		}
		return none, err
	}
	defer func() { _ = f.Close() }()
	if err := flockFile(f, syscall.LOCK_SH); err != nil {
		return none, err
	}
	defer func() { _ = flockFile(f, syscall.LOCK_UN) }()
	content, _, err := read(f)
	return content, err
}
