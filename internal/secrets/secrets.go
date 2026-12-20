package secrets

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if info, statErr := os.Stat(p); statErr == nil {
			if perm := info.Mode().Perm(); perm&0o077 != 0 {
				s.permWarnings = append(s.permWarnings, fmt.Sprintf("%s has mode %04o; expected 0600", p, perm))
			}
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
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
		q := v[0]
		if end := strings.IndexByte(v[1:], q); end >= 0 {
			rest := strings.TrimSpace(v[end+2:])
			if rest == "" || strings.HasPrefix(rest, "#") {
				return v[1 : end+1]
			}
		}
	}
	if idx := strings.IndexByte(v, '#'); idx >= 0 {
		v = v[:idx]
	}
	return strings.TrimSpace(v)
}

func (s *Store) Lookup(names ...string) (string, string, string, bool) {
	if s == nil {
		return "", "", "", false
	}
	for _, name := range names {
		if v := strings.TrimSpace(s.getenv(name)); v != "" {
			return v, name, "env", true
		}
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
	for _, req := range reqs {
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
