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
	return checkJSONObjectKeys(dec)
}

func checkJSONValue(dec *json.Decoder, tok json.Token) error {
	switch tok {
	case json.Delim('{'):
		return checkJSONObjectKeys(dec)
	case json.Delim('['):
		return checkJSONArrayKeys(dec)
	default:
		return nil
	}
}

func checkJSONObjectKeys(dec *json.Decoder) error {
	var seen []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("parse policy json: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("parse policy json: expected string key, got %T", tok)
		}
		if prev, dup := findEqualFoldKey(seen, key); dup {
			return fmt.Errorf("duplicate policy key %q repeats %q", key, prev)
		}
		seen = append(seen, key)
		valTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("parse policy json: %w", err)
		}
		if err := checkJSONValue(dec, valTok); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("parse policy json: %w", err)
	}
	if endTok != json.Delim('}') {
		return fmt.Errorf("parse policy json: expected '}', got %v", endTok)
	}
	return nil
}

func checkJSONArrayKeys(dec *json.Decoder) error {
	for dec.More() {
		valTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("parse policy json: %w", err)
		}
		if err := checkJSONValue(dec, valTok); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("parse policy json: %w", err)
	}
	if endTok != json.Delim(']') {
		return fmt.Errorf("parse policy json: expected ']', got %v", endTok)
	}
	return nil
}

func findEqualFoldKey(seen []string, key string) (string, bool) {
	for _, prev := range seen {
		if strings.EqualFold(prev, key) {
			return prev, true
		}
	}
	return "", false
}
