package secrets

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

var (
	ErrSecretFilePermission   = errors.New("secrets: file permissions must be 0600")
	ErrSecretFileSymlink      = errors.New("secrets: file must not be a symlink")
	ErrSecretFileInodeChanged = errors.New("secrets: file inode changed during open")
	ErrSecretFileTooLarge     = errors.New("secrets: file exceeds maximum size")
)

func ReadSecureFile(path string, maxBytes int64) ([]byte, error) {
	data, _, err := readSecureFileDetailed(path, maxBytes)
	return data, err
}

func readSecureFileDetailed(path string, maxBytes int64) ([]byte, string, error) {
	if maxBytes <= 0 {
		err := fmt.Errorf("%w: maxBytes must be positive", ErrSecretFileTooLarge)
		return nil, err.Error(), err
	}
	preInfo, err := os.Lstat(path)
	if err != nil {
		return nil, secretFileAccessWarning(err), err
	}
	if err := checkSecretFileInfo(path, preInfo); err != nil {
		return nil, err.Error(), err
	}
	return readOpenedSecureFile(path, preInfo, maxBytes)
}

func readOpenedSecureFile(path string, preInfo os.FileInfo, maxBytes int64) ([]byte, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, secretFileAccessWarning(err), err
	}
	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return nil, secretFileAccessWarning(statErr), statErr
	}
	if err := checkOpenedSecretFile(path, preInfo, info); err != nil {
		_ = f.Close()
		return nil, err.Error(), err
	}
	b, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	_ = f.Close()
	if readErr != nil {
		return nil, secretFileAccessWarning(readErr), readErr
	}
	if int64(len(b)) > maxBytes {
		err := fmt.Errorf("%w: %s exceeds maximum size of %d bytes", ErrSecretFileTooLarge, path, maxBytes)
		return nil, err.Error(), err
	}
	return b, "", nil
}

func checkOpenedSecretFile(path string, preInfo, info os.FileInfo) error {
	if err := checkSecretFileInfo(path, info); err != nil {
		return err
	}
	if !os.SameFile(preInfo, info) {
		return fmt.Errorf("%w: %s changed inode during open; expected stable regular 0600 file", ErrSecretFileInodeChanged, path)
	}
	return nil
}

func checkSecretFileInfo(p string, info os.FileInfo) error {
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink, not a regular file (mode %s); expected regular 0600 file", ErrSecretFileSymlink, p, mode.String())
	}
	if !mode.IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file (mode %s); expected regular 0600 file", ErrSecretFilePermission, p, mode.String())
	}
	if mode.Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o; expected 0600", ErrSecretFilePermission, p, mode.Perm())
	}
	return nil
}

func secretFileAccessWarning(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	return err.Error()
}
