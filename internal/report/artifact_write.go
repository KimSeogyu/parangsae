package report

import "github.com/KimSeogyu/parangsae/internal/forward"

func VerifyWritablePath(path string) error {
	return forward.VerifyWritable(path)
}

func WriteArtifactFile(path string, data []byte) error {
	return forward.WriteFileAtomic(path, data, 0o600, 0o755)
}
