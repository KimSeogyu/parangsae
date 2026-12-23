package secrets

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxSecretsFileBytes = 1 << 20

var (
	ErrInsecurePermissions     = errors.New("secrets: secret file permissions must be 0600")
	ErrIncompleteCredentialSet = errors.New("secrets: incomplete credential set")
)

type InsecurePermissionsError struct {
	Violations []string
}

func (e *InsecurePermissionsError) Error() string {
	return fmt.Sprintf("%s (%s)", ErrInsecurePermissions.Error(), strings.Join(e.Violations, "; "))
}

func (*InsecurePermissionsError) Unwrap() error {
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
	if override := strings.TrimSpace(os.Getenv("PARANGSAE_SECRETS_FILE")); override != "" {
		return []string{filepath.Clean(override)}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return []string{filepath.Join(home, ".config", "parangsae", "secrets.env")}
	}
	return nil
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

func checkSecretFileInfo(p string, info os.FileInfo) string {
	if !info.Mode().IsRegular() {
		return fmt.Sprintf("%s is not a regular file (mode %s); expected regular 0600 file", p, info.Mode().String())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Sprintf("%s has mode %04o; expected 0600", p, info.Mode().Perm())
	}
	return ""
}

func secretFileAccessWarning(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	return err.Error()
}

func loadSecretFile(p string) (map[string]string, string, bool) {
	preInfo, err := os.Lstat(p)
	if err != nil {
		return nil, secretFileAccessWarning(err), false
	}
	if warn := checkSecretFileInfo(p, preInfo); warn != "" {
		return nil, warn, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, secretFileAccessWarning(err), false
	}
	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return nil, secretFileAccessWarning(statErr), false
	}
	if warn := checkSecretFileInfo(p, info); warn != "" {
		_ = f.Close()
		return nil, warn, false
	}
	if !os.SameFile(preInfo, info) {
		_ = f.Close()
		return nil, fmt.Sprintf("%s changed inode during open; expected stable regular 0600 file", p), false
	}
	b, readErr := io.ReadAll(io.LimitReader(f, maxSecretsFileBytes+1))
	_ = f.Close()
	if readErr != nil {
		return nil, secretFileAccessWarning(readErr), false
	}
	if len(b) > maxSecretsFileBytes {
		return nil, fmt.Sprintf("%s exceeds maximum size of %d bytes", p, maxSecretsFileBytes), false
	}
	return ParseEnvBytes(b), "", true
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
		values, warn, ok := loadSecretFile(p)
		if warn != "" {
			s.permWarnings = append(s.permWarnings, warn)
			continue
		}
		if !ok {
			continue
		}
		s.loaded = append(s.loaded, loadedFile{
			path:   p,
			values: values,
		})
	}
	return s
}

type valueSource struct {
	name string
	get  func(string) string
}

func (lf loadedFile) value(name string) string {
	return lf.values[name]
}

func (s *Store) sources() []valueSource {
	out := make([]valueSource, 0, len(s.loaded)+1)
	out = append(out, valueSource{name: "env", get: s.getenv})
	for _, lf := range s.loaded {
		out = append(out, valueSource{name: lf.path, get: lf.value})
	}
	return out
}

func (src valueSource) first(names []string) (string, string, bool) {
	for _, name := range names {
		if v := strings.TrimSpace(src.get(name)); v != "" {
			return v, name, true
		}
	}
	return "", "", false
}

type LookupResult struct {
	Value  string
	Name   string
	Source string
}

func (s *Store) Lookup(names ...string) (LookupResult, bool) {
	if s == nil {
		return LookupResult{}, false
	}
	sources := s.sources()
	for _, name := range names {
		for _, src := range sources {
			if v := strings.TrimSpace(src.get(name)); v != "" {
				return LookupResult{Value: v, Name: name, Source: src.name}, true
			}
		}
	}
	return LookupResult{}, false
}

func (s *Store) Inspect(reqs []Requirement) []FieldStatus {
	out := make([]FieldStatus, 0, len(reqs))
	for _, req := range reqs {
		res, ok := s.Lookup(req.Names...)
		accepted := append([]string(nil), req.Names...)
		out = append(out, FieldStatus{
			Label:       req.Label,
			Present:     ok,
			MatchedName: res.Name,
			Source:      res.Source,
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
		res, ok := s.Lookup(req.Names...)
		if !ok || res.Source != "env" {
			needsFile = true
		}
		if !ok {
			missing = append(missing, FieldStatus{
				Label:    req.Label,
				Present:  false,
				Accepted: append([]string(nil), req.Names...),
			})
			continue
		}
		values[req.Label] = res.Value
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
