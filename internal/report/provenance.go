package report

func shortDigest(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:16] + "..."
}
