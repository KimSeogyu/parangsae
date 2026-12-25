package secrets

import (
	"fmt"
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
	return forward.WriteFileAtomic(path, data, 0o600, 0o700)
}
