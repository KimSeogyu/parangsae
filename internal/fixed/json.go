package fixed

import (
	"bytes"
	"encoding/json"
)

func isPlainJSONString(data []byte) bool {
	last := len(data) - 1
	if last < 1 || data[0] != '"' || data[last] != '"' {
		return false
	}
	for _, c := range data[1:last] {
		if c < ' ' || c > '~' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func UnquoteJSON(data []byte) (string, error) {
	if isPlainJSONString(data) {
		return string(data[1 : len(data)-1]), nil
	}
	var raw string
	err := json.Unmarshal(data, &raw)
	return raw, err
}

func (b Bps) MarshalJSON() ([]byte, error) { return json.Marshal(b.ticks) }

func (b *Bps) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	parsed, err := NewBps(v)
	if err != nil {
		return err
	}
	*b = parsed
	return nil
}
