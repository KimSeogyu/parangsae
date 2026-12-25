package secrets

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func ReadTokenCacheFile(path string, maxBytes int64) ([]byte, error) {
	return ReadSecureFile(path, maxBytes)
}

func WriteTokenCacheFile(path string, data []byte) error {
	if _, name := filepath.Split(path); name == "" || name == "." || name == ".." {
		return fmt.Errorf("secrets: invalid token cache path %q", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("secrets: create token cache dir: %w", err)
	}
	return forward.WriteFileAtomic(path, data, 0o600)
}
