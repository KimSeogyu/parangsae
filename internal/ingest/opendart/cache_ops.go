package opendart

import (
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func WriteCacheFile(path string, data []byte) error {
	return forward.WriteFileAtomic(path, data, 0o600, 0o755)
}

func RemoveCacheFile(path string) error {
	return forward.RemoveFile(path)
}
