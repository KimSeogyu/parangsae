package forward

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const maxJSONLLineBytes = 4 * 1024 * 1024

var (
	ErrDuplicateDate      = errors.New("forward: entry for date already exists")
	ErrCorruptLedger      = errors.New("forward: corrupt ledger line")
	ErrHashMismatch       = errors.New("forward: sha256 mismatch")
	ErrEmptyHypothesis    = errors.New("forward: hypothesis id required")
	ErrMissingPrereg      = errors.New("forward: preregistration sha256 required for holdout")
	ErrMissingHoldoutSHA  = errors.New("forward: HoldoutSHA256 required for holdout trial")
	ErrInvalidEntry       = errors.New("forward: invalid record fields")
	ErrHoldoutAlreadyUsed = errors.New("forward: holdout already unlocked for hypothesis or prereg")
	ErrPathOutsideRoot    = errors.New("forward: source path outside repo root")
	ErrDuplicateSource    = errors.New("forward: duplicate source path in manifest")
	ErrTrialChainBroken   = errors.New("forward: trial log hash chain broken")
	errNamesDirectory     = errors.New("forward: path names a directory, not a file")

	ErrInvalidHoldoutResult = errors.New("forward: holdout result does not close an open holdout unlock")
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

func syncDir(dir string) error {
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func stageBeside(path string, data []byte, perm os.FileMode) (string, error) {
	if _, name := filepath.Split(path); name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("%w: %q", errNamesDirectory, path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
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
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return "", fmt.Errorf("atomic chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("atomic close: %w", err)
	}
	return tmpName, nil
}

func VerifyWritable(path string) error {
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	for _, dir := range missingParents(path) {
		defer func() { _ = os.Remove(dir) }()
	}
	tmpName, err := stageBeside(path, nil, 0o600)
	if err != nil {
		return err
	}
	if err := os.Remove(tmpName); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func missingParents(path string) []string {
	var topDown []string
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			return topDown
		}
		topDown = slices.Insert(topDown, 0, dir)
	}
}

func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmpName, err := stageBeside(path, data, perm)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("atomic rename: %w", err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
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

func readJSONLLocked[T any](f *os.File) ([]T, int64, error) {
	size, err := checkTailAndRewind(f)
	if err != nil {
		return nil, 0, err
	}
	if size == 0 {
		return nil, 0, nil
	}
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, 0, fmt.Errorf("%w: %w", ErrCorruptLedger, err)
		}
		out = append(out, row)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrCorruptLedger, err)
	}
	return out, size, nil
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
		if err := syncDir(dir); err != nil {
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

func openLockedAppendFile(path string) (lockedAppendFile, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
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
