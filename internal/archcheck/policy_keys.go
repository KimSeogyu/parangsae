package archcheck

import (
	"encoding/json"
	"fmt"
	"strings"
)

func rejectRepeatedPolicyKeys(src string) error {
	dec := json.NewDecoder(strings.NewReader(src))
	root, err := dec.Token()
	if err != nil {
		return fmt.Errorf("parse policy json: %w", err)
	}
	if root != json.Delim('{') {
		return fmt.Errorf("parse policy json: root must be an object, got %v", root)
	}
	var seen []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("parse policy json: %w", err)
		}
		key := fmt.Sprint(tok)
		for _, prev := range seen {
			if strings.EqualFold(prev, key) {
				return fmt.Errorf("duplicate policy key %q repeats %q", key, prev)
			}
		}
		seen = append(seen, key)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return fmt.Errorf("parse policy json: %w", err)
		}
	}
	return nil
}
