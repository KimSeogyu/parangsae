package report

import "strings"

func shortDigest(s string) string {
	if _, digest, ok := strings.Cut(s, "sha256:"); ok {
		s = digest
	}
	if len(s) <= 16 {
		return s
	}
	return s[:16] + "..."
}
