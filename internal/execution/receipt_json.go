package execution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const maxReceiptJSONDepth = 64

func walkStrictJSONObject(dec *json.Decoder, depth int) error {
	if depth > maxReceiptJSONDepth {
		return errors.New("json nesting depth exceeded")
	}
	seenLower := make(map[string]bool)
	var seenKeys []string
	for dec.More() {
		key, err := nextUniqueObjectKey(dec, seenLower, seenKeys)
		if err != nil {
			return err
		}
		seenLower[strings.ToLower(key)] = true
		seenKeys = append(seenKeys, key)
		if err := walkStrictJSONValue(dec, depth); err != nil {
			return err
		}
	}
	return expectClosingDelim(dec, '}', "object brace")
}

func nextUniqueObjectKey(dec *json.Decoder, seenLower map[string]bool, seenKeys []string) (string, error) {
	kt, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, ok := kt.(string)
	if !ok {
		return "", fmt.Errorf("expected object key string, got %T", kt)
	}
	if seenLower[strings.ToLower(key)] {
		return "", fmt.Errorf("duplicate json object key %q", key)
	}
	for _, prev := range seenKeys {
		if strings.EqualFold(prev, key) {
			return "", fmt.Errorf("duplicate folded json object key %q", key)
		}
	}
	return key, nil
}

func expectClosingDelim(dec *json.Decoder, want json.Delim, label string) error {
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != want {
		return fmt.Errorf("expected closing %s, got %v", label, endTok)
	}
	return nil
}

func walkStrictJSONArray(dec *json.Decoder, depth int) error {
	if depth > maxReceiptJSONDepth {
		return errors.New("json nesting depth exceeded")
	}
	for dec.More() {
		if err := walkStrictJSONValue(dec, depth); err != nil {
			return err
		}
	}
	return expectClosingDelim(dec, ']', "array bracket")
}

func walkStrictJSONValue(dec *json.Decoder, depth int) error {
	vt, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := vt.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		return walkStrictJSONObject(dec, depth+1)
	case '[':
		return walkStrictJSONArray(dec, depth+1)
	default:
		return fmt.Errorf("unexpected json delimiter %q", d)
	}
}

func validateStrictReceiptJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return errors.New("receipt root must be a JSON object")
	}
	if err := walkStrictJSONObject(dec, 1); err != nil {
		return err
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected trailing token %v", extra)
	}
	return nil
}
