package forward

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func VerifyWritable(path string) error {
	if err := requireFileName(path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	dir := filepath.Dir(path)
	if existing := nearestExisting(dir); existing != dir {
		return rehearseWriteInside(existing, path)
	}
	tmpName, err := stageBeside(path, nil, 0o600, 0o755)
	if err != nil {
		return err
	}
	return cmp.Or(os.Remove(tmpName), SyncDir(dir))
}

func nearestExisting(dir string) string {
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}

func rehearseWriteInside(existing, path string) error {
	missing, err := filepath.Rel(existing, path)
	if err != nil {
		return err
	}
	private, err := os.MkdirTemp(existing, ".tmp-*")
	if err != nil {
		return err
	}
	return errors.Join(WriteFileAtomic(filepath.Join(private, missing), nil, 0o600, 0o755), os.RemoveAll(private))
}
