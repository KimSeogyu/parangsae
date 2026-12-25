package forward

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

const maxReceiptJSONDepth = 64

type canonicalKV struct {
	key string
	val []byte
}

func parseCanonicalValue(dec *json.Decoder, depth int) ([]byte, error) {
	if depth > maxCanonicalJSONDepth {
		return nil, ErrInvalidEntry
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, ErrInvalidEntry
	}
	return parseCanonicalFromToken(dec, tok, depth)
}

func parseCanonicalObjectField(dec *json.Decoder, seen map[string]bool, depth int) (canonicalKV, error) {
	kt, err := dec.Token()
	if err != nil {
		return canonicalKV{}, ErrInvalidEntry
	}
	key, ok := kt.(string)
	if !ok || seen[key] {
		return canonicalKV{}, ErrInvalidEntry
	}
	seen[key] = true
	valBytes, err := parseCanonicalValue(dec, depth+1)
	if err != nil {
		return canonicalKV{}, err
	}
	return canonicalKV{key: key, val: valBytes}, nil
}

func encodeCanonicalFields(fields []canonicalKV) ([]byte, error) {
	sort.Slice(fields, func(i, j int) bool {
		return fields[i].key < fields[j].key
	})
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(f.key)
		if err != nil {
			return nil, ErrInvalidEntry
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(f.val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func parseCanonicalObject(dec *json.Decoder, depth int) ([]byte, error) {
	seen := make(map[string]bool)
	var fields []canonicalKV
	for dec.More() {
		kv, err := parseCanonicalObjectField(dec, seen, depth)
		if err != nil {
			return nil, err
		}
		fields = append(fields, kv)
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, ErrInvalidEntry
	}
	return encodeCanonicalFields(fields)
}

func parseCanonicalArray(dec *json.Decoder, depth int) ([]byte, error) {
	var elems [][]byte
	for dec.More() {
		el, err := parseCanonicalValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		elems = append(elems, el)
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim(']') {
		return nil, ErrInvalidEntry
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, el := range elems {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(el)
	}
	buf.WriteByte(']')
	return buf.Bytes(), nil
}

func parseCanonicalFromToken(dec *json.Decoder, tok json.Token, depth int) ([]byte, error) {
	if depth > maxCanonicalJSONDepth {
		return nil, ErrInvalidEntry
	}
	switch v := tok.(type) {
	case json.Delim:
		return parseCanonicalDelim(dec, v, depth)
	case json.Number:
		cs, err := canonicalizeJSONNumber(string(v))
		if err != nil {
			return nil, err
		}
		return []byte(cs), nil
	case string:
		return json.Marshal(v)
	case bool:
		if v {
			return []byte("true"), nil
		}
		return []byte("false"), nil
	case nil:
		return []byte("null"), nil
	default:
		return nil, ErrInvalidEntry
	}
}

func parseCanonicalDelim(dec *json.Decoder, d json.Delim, depth int) ([]byte, error) {
	switch d {
	case '{':
		return parseCanonicalObject(dec, depth)
	case '[':
		return parseCanonicalArray(dec, depth)
	default:
		return nil, ErrInvalidEntry
	}
}

func CanonicalJSONBytes(raw json.RawMessage) ([]byte, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	out, err := parseCanonicalValue(dec, 0)
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

func CanonicalJSONEqual(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if (len(a) == 0) != (len(b) == 0) {
		return false
	}
	ca, okA := CanonicalJSONBytes(a)
	cb, okB := CanonicalJSONBytes(b)
	if !okA || !okB {
		return false
	}
	return bytes.Equal(ca, cb)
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
	return ensureDecoderTokenEOF(dec)
}

func ensureDecoderTokenEOF(dec *json.Decoder) error {
	extra, err := dec.Token()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("unexpected trailing token %v", extra)
}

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
