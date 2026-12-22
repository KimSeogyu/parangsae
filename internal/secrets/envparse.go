package secrets

import "strings"

func ParseEnvBytes(data []byte) map[string]string {
	normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
	out := make(map[string]string)
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		k, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if v := parseEnvValue(rawVal); v != "" {
			out[k] = v
		}
	}
	return out
}

func isValidTrailingComment(rest string) bool {
	trimmed := strings.TrimSpace(rest)
	return trimmed == "" || strings.HasPrefix(trimmed, "#")
}

func parseSingleQuotedValue(v string) string {
	end := strings.IndexByte(v[1:], '\'')
	if end < 0 || !isValidTrailingComment(v[end+2:]) {
		return ""
	}
	return v[1 : end+1]
}

func decodeEscapeByte(ch byte) (byte, bool) {
	switch ch {
	case '"':
		return '"', true
	case '\\':
		return '\\', true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	default:
		return ch, false
	}
}

func parseDoubleQuotedValue(v string) string {
	var sb strings.Builder
	for i := 1; i < len(v); i++ {
		ch := v[i]
		if ch == '\\' && i+1 < len(v) {
			i++
			decoded, known := decodeEscapeByte(v[i])
			if !known {
				sb.WriteByte('\\')
			}
			sb.WriteByte(decoded)
			continue
		}
		if ch == '"' {
			if isValidTrailingComment(v[i+1:]) {
				return sb.String()
			}
			return ""
		}
		sb.WriteByte(ch)
	}
	return ""
}

func parseUnquotedValue(v string) string {
	for i := 1; i < len(v); i++ {
		if v[i] == '#' && (v[i-1] == ' ' || v[i-1] == '\t') {
			return ""
		}
	}
	return v
}

func parseEnvValue(raw string) string {
	hasLeadingSpace := len(raw) > 0 && (raw[0] == ' ' || raw[0] == '\t')
	v := strings.TrimSpace(raw)
	if v == "" || (hasLeadingSpace && strings.HasPrefix(v, "#")) {
		return ""
	}
	switch v[0] {
	case '\'':
		return parseSingleQuotedValue(v)
	case '"':
		return parseDoubleQuotedValue(v)
	default:
		return parseUnquotedValue(v)
	}
}
