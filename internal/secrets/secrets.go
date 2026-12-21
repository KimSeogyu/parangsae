package secrets

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxSecretsFileBytes = 1 << 20

var ErrInsecurePermissions = errors.New("secrets: secret file permissions must be 0600")

type InsecurePermissionsError struct {
	Violations []string
}

func (e *InsecurePermissionsError) Error() string {
	return fmt.Sprintf("%s (%s)", ErrInsecurePermissions.Error(), strings.Join(e.Violations, "; "))
}

func (e *InsecurePermissionsError) Unwrap() error {
	return ErrInsecurePermissions
}

type Requirement struct {
	Label string
	Names []string
}

type FieldStatus struct {
	Label       string   `json:"label"`
	Present     bool     `json:"present"`
	MatchedName string   `json:"matched_name,omitempty"`
	Source      string   `json:"source,omitempty"`
	Accepted    []string `json:"accepted"`
}

type MissingError struct {
	SearchedFiles []string
	Missing       []FieldStatus
}

func (e *MissingError) Error() string {
	parts := make([]string, 0, len(e.Missing))
	for _, m := range e.Missing {
		parts = append(parts, fmt.Sprintf("%s (%s)", m.Label, strings.Join(m.Accepted, "|")))
	}
	if len(e.SearchedFiles) == 0 {
		return fmt.Sprintf("secrets: missing %s (checked env only)", strings.Join(parts, ", "))
	}
	return fmt.Sprintf("secrets: missing %s (checked env and %s)", strings.Join(parts, ", "), strings.Join(e.SearchedFiles, ", "))
}

type loadedFile struct {
	path   string
	values map[string]string
}

type Store struct {
	getenv       func(string) string
	searched     []string
	loaded       []loadedFile
	permWarnings []string
}

func (s Store) String() string {
	return fmt.Sprintf("secrets.Store{searched:%d, loaded:%d, warnings:%d}", len(s.searched), len(s.loaded), len(s.permWarnings))
}

func (s Store) GoString() string {
	return s.String()
}

func DefaultPaths() []string {
	var candidates []string
	if override := strings.TrimSpace(os.Getenv("PARANGSAE_SECRETS_FILE")); override != "" {
		candidates = append(candidates, override)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".config", "parangsae", "secrets.env"))
	}
	seen := make(map[string]bool, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		cleaned := filepath.Clean(p)
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}

func DefaultCacheDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv("PARANGSAE_CACHE_DIR")); override != "" {
		return filepath.Clean(override), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("secrets: resolve user home dir: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("secrets: empty user home dir")
	}
	return filepath.Join(home, ".cache", "parangsae"), nil
}

func Load() *Store {
	return LoadFrom(DefaultPaths(), os.Getenv)
}

func LoadFrom(paths []string, getenv func(string) string) *Store {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	s := &Store{
		getenv:   getenv,
		searched: append([]string(nil), paths...),
	}
	for _, p := range paths {
		preInfo, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if !preInfo.Mode().IsRegular() {
			s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s is not a regular file (mode %s); expected regular 0600 file", p, preInfo.Mode().String()))
			continue
		}
		if preInfo.Mode().Perm()&0o077 != 0 {
			s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s has mode %04o; expected 0600", p, preInfo.Mode().Perm()))
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			continue
		}
		if !os.SameFile(preInfo, info) || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			switch {
			case !info.Mode().IsRegular():
				s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s is not a regular file (mode %s); expected regular 0600 file", p, info.Mode().String()))
			case info.Mode().Perm()&0o077 != 0:
				s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s has mode %04o; expected 0600", p, info.Mode().Perm()))
			default:
				s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s changed inode during open; expected stable regular 0600 file", p))
			}
			_ = f.Close()
			continue
		}
		b, readErr := io.ReadAll(io.LimitReader(f, maxSecretsFileBytes+1))
		_ = f.Close()
		if readErr != nil {
			continue
		}
		if len(b) > maxSecretsFileBytes {
			s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s exceeds maximum size of %d bytes", p, maxSecretsFileBytes))
			continue
		}
		s.loaded = append(s.loaded, loadedFile{
			path:   p,
			values: ParseEnvBytes(b),
		})
	}
	return s
}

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
		v := parseEnvValue(rawVal)
		if v != "" {
			out[k] = v
		}
	}
	return out
}

func parseEnvValue(raw string) string {
	hasLeadingSpace := len(raw) > 0 && (raw[0] == ' ' || raw[0] == '\t')
	v := strings.TrimSpace(raw)
	if v == "" || (hasLeadingSpace && strings.HasPrefix(v, "#")) {
		return ""
	}
	if v[0] == '\'' {
		end := strings.IndexByte(v[1:], '\'')
		if end < 0 {
			return ""
		}
		rest := strings.TrimSpace(v[end+2:])
		if rest == "" || strings.HasPrefix(rest, "#") {
			return v[1 : end+1]
		}
		return ""
	}
	if v[0] == '"' {
		var sb strings.Builder
		for i := 1; i < len(v); i++ {
			ch := v[i]
			if ch == '\\' && i+1 < len(v) {
				i++
				switch v[i] {
				case '"':
					sb.WriteByte('"')
				case '\\':
					sb.WriteByte('\\')
				case 'n':
					sb.WriteByte('\n')
				case 'r':
					sb.WriteByte('\r')
				case 't':
					sb.WriteByte('\t')
				default:
					sb.WriteByte('\\')
					sb.WriteByte(v[i])
				}
				continue
			}
			if ch == '"' {
				rest := strings.TrimSpace(v[i+1:])
				if rest == "" || strings.HasPrefix(rest, "#") {
					return sb.String()
				}
				return ""
			}
			sb.WriteByte(ch)
		}
		return ""
	}
	for i := 1; i < len(v); i++ {
		if v[i] == '#' && (v[i-1] == ' ' || v[i-1] == '\t') {
			return ""
		}
	}
	return v
}

func (s *Store) lookupEnv(names ...string) (string, string, bool) {
	if s == nil {
		return "", "", false
	}
	for _, name := range names {
		if v := strings.TrimSpace(s.getenv(name)); v != "" {
			return v, name, true
		}
	}
	return "", "", false
}

func (s *Store) Lookup(names ...string) (string, string, string, bool) {
	if s == nil {
		return "", "", "", false
	}
	if v, name, ok := s.lookupEnv(names...); ok {
		return v, name, "env", true
	}
	for _, lf := range s.loaded {
		for _, name := range names {
			if v := strings.TrimSpace(lf.values[name]); v != "" {
				return v, name, lf.path, true
			}
		}
	}
	return "", "", "", false
}

func (s *Store) Inspect(reqs []Requirement) []FieldStatus {
	out := make([]FieldStatus, 0, len(reqs))
	for _, req := range reqs {
		_, matched, src, ok := s.Lookup(req.Names...)
		accepted := append([]string(nil), req.Names...)
		out = append(out, FieldStatus{
			Label:       req.Label,
			Present:     ok,
			MatchedName: matched,
			Source:      src,
			Accepted:    accepted,
		})
	}
	return out
}

func (s *Store) Resolve(reqs []Requirement) (map[string]string, error) {
	values := make(map[string]string, len(reqs))
	var missing []FieldStatus
	needsFile := false
	for _, req := range reqs {
		if _, _, inEnv := s.lookupEnv(req.Names...); !inEnv {
			needsFile = true
		}
		v, _, _, ok := s.Lookup(req.Names...)
		if !ok {
			missing = append(missing, FieldStatus{
				Label:    req.Label,
				Present:  false,
				Accepted: append([]string(nil), req.Names...),
			})
			continue
		}
		values[req.Label] = v
	}
	if needsFile && s != nil && len(s.permWarnings) > 0 {
		return nil, &InsecurePermissionsError{
			Violations: s.PermissionWarnings(),
		}
	}
	if len(missing) > 0 {
		var searched []string
		if s != nil {
			searched = append([]string(nil), s.searched...)
		}
		return nil, &MissingError{
			SearchedFiles: searched,
			Missing:       missing,
		}
	}
	return values, nil
}

func (s *Store) SearchedPaths() []string {
	if s == nil {
		return nil
	}
	return append([]string(nil), s.searched...)
}

func (s *Store) LoadedPaths() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.loaded))
	for _, lf := range s.loaded {
		out = append(out, lf.path)
	}
	return out
}

func (s *Store) PermissionWarnings() []string {
	if s == nil {
		return nil
	}
	return append([]string(nil), s.permWarnings...)
}
