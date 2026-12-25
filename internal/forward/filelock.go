package forward

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var ErrFileLocked = errors.New("forward: lock file is held by another process")

type FileLock struct {
	file *os.File
}

func AcquireFileLock(path string, dirPerm os.FileMode) (*FileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), dirPerm); err != nil {
		return nil, fmt.Errorf("lock mkdir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock open: %w", err)
	}
	if err := flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrFileLocked, path)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &FileLock{file: f}, nil
}

func (l *FileLock) Release() error {
	return errors.Join(flockFile(l.file, syscall.LOCK_UN), l.file.Close())
}
