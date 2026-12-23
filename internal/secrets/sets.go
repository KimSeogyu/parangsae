package secrets

import (
	"fmt"
	"strings"
)

type CredentialSet struct {
	Name     string
	Required []Requirement
	Optional []Requirement
}

type ResolvedSet struct {
	Name   string
	Source string
	Values map[string]string
	Names  map[string]string
}

type incompleteSetError struct {
	Set     string
	Source  string
	Found   []string
	Missing []FieldStatus
}

func (e *incompleteSetError) Error() string {
	parts := make([]string, 0, len(e.Missing))
	for _, m := range e.Missing {
		parts = append(parts, fmt.Sprintf("%s (%s)", m.Label, strings.Join(m.Accepted, "|")))
	}
	return fmt.Sprintf("%s: %s from %s has %s but is missing %s; names from other sets or sources are never combined", ErrIncompleteCredentialSet.Error(), e.Set, e.Source, strings.Join(e.Found, ", "), strings.Join(parts, ", "))
}

func (*incompleteSetError) Unwrap() error {
	return ErrIncompleteCredentialSet
}

func setNames(set CredentialSet) []string {
	var out []string
	for _, req := range set.Required {
		out = append(out, req.Names...)
	}
	for _, req := range set.Optional {
		out = append(out, req.Names...)
	}
	return out
}

func acceptedAcrossSets(sets []CredentialSet, label string) []string {
	var out []string
	for _, set := range sets {
		for _, req := range set.Required {
			if req.Label == label {
				out = append(out, req.Names...)
			}
		}
	}
	return out
}

func labelsAcrossSets(sets []CredentialSet) []FieldStatus {
	if len(sets) == 0 {
		return nil
	}
	out := make([]FieldStatus, 0, len(sets[0].Required))
	for _, req := range sets[0].Required {
		out = append(out, FieldStatus{Label: req.Label, Accepted: acceptedAcrossSets(sets, req.Label)})
	}
	return out
}

func (s *Store) selectSet(sets []CredentialSet) (CredentialSet, valueSource, bool) {
	if s == nil {
		return CredentialSet{}, valueSource{}, false
	}
	sources := s.sources()
	for _, set := range sets {
		names := setNames(set)
		for _, src := range sources {
			if _, _, ok := src.first(names); ok {
				return set, src, true
			}
		}
	}
	return CredentialSet{}, valueSource{}, false
}

func (src valueSource) matchLabel(set CredentialSet, label string) (string, bool) {
	for _, req := range set.Required {
		if req.Label != label {
			continue
		}
		if _, name, ok := src.first(req.Names); ok {
			return name, true
		}
	}
	return "", false
}

func (s *Store) InspectSet(sets []CredentialSet) []FieldStatus {
	out := labelsAcrossSets(sets)
	set, src, chosen := s.selectSet(sets)
	if !chosen {
		return out
	}
	for i := range out {
		if name, ok := src.matchLabel(set, out[i].Label); ok {
			out[i].Present = true
			out[i].MatchedName = name
			out[i].Source = src.name
		}
	}
	return out
}

func resolveFromSource(set CredentialSet, src valueSource) (ResolvedSet, []string, []FieldStatus) {
	res := ResolvedSet{Name: set.Name, Source: src.name, Values: make(map[string]string), Names: make(map[string]string)}
	var found []string
	var missing []FieldStatus
	for _, req := range set.Required {
		v, name, ok := src.first(req.Names)
		if !ok {
			missing = append(missing, FieldStatus{Label: req.Label, Accepted: append([]string(nil), req.Names...)})
			continue
		}
		res.Values[req.Label] = v
		res.Names[req.Label] = name
		found = append(found, name)
	}
	for _, opt := range set.Optional {
		if v, name, ok := src.first(opt.Names); ok {
			res.Values[opt.Label] = v
			res.Names[opt.Label] = name
			found = append(found, name)
		}
	}
	return res, found, missing
}

func (s *Store) insecureFilesError() error {
	if s == nil || len(s.permWarnings) == 0 {
		return nil
	}
	return &InsecurePermissionsError{Violations: s.PermissionWarnings()}
}

func (s *Store) ResolveSet(sets []CredentialSet) (ResolvedSet, error) {
	set, src, chosen := s.selectSet(sets)
	if !chosen {
		if err := s.insecureFilesError(); err != nil {
			return ResolvedSet{}, err
		}
		return ResolvedSet{}, &MissingError{SearchedFiles: s.SearchedPaths(), Missing: labelsAcrossSets(sets)}
	}
	res, found, missing := resolveFromSource(set, src)
	envTopSet := src.name == "env" && set.Name == sets[0].Name
	if len(missing) > 0 || !envTopSet {
		if err := s.insecureFilesError(); err != nil {
			return ResolvedSet{}, err
		}
	}
	if len(missing) > 0 {
		return ResolvedSet{}, &incompleteSetError{Set: set.Name, Source: src.name, Found: found, Missing: missing}
	}
	return res, nil
}
