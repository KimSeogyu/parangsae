package secrets

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func ReadTokenCacheFile(path string, maxBytes int64) ([]byte, error) {
	return ReadSecureFile(path, maxBytes)
}

func isValidTokenCacheName(name string) bool {
	if name == "kis_token.json" {
		return true
	}
	return strings.HasPrefix(name, "kis_token_") && strings.HasSuffix(name, ".json") && len(name) > len("kis_token_.json")
}

func WriteTokenCacheFile(path string, data []byte) error {
	if _, name := filepath.Split(path); !isValidTokenCacheName(name) {
		return fmt.Errorf("secrets: invalid token cache path %q", path)
	}
	return forward.WriteFileAtomic(path, data, 0o600, 0o700)
}
