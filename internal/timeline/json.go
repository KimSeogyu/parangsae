package timeline

import (
	"encoding/json"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func (d Date) MarshalJSON() ([]byte, error) {
	if d.IsZero() {
		return json.Marshal("")
	}
	return json.Marshal(d.ISO())
}

func (d *Date) UnmarshalJSON(data []byte) error {
	raw, err := fixed.UnquoteJSON(data)
	if err != nil {
		return err
	}
	if raw == "" {
		*d = Date{}
		return nil
	}
	parsed, err := ParseDate(raw)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

const maxPlainMicrosDigits = 18

func unmarshalMicros(data []byte) (int64, error) {
	if len(data) == 0 || len(data) > maxPlainMicrosDigits || data[0] == '0' {
		return unmarshalInt64(data)
	}
	var v int64
	for _, c := range data {
		if c < '0' || c > '9' {
			return unmarshalInt64(data)
		}
		v = v*10 + int64(c-'0')
	}
	return v, nil
}

func unmarshalInt64(data []byte) (int64, error) {
	var v int64
	err := json.Unmarshal(data, &v)
	return v, err
}

func (t EventTs) MarshalJSON() ([]byte, error) { return json.Marshal(int64(t.us)) }
func (t *EventTs) UnmarshalJSON(data []byte) error {
	v, err := unmarshalMicros(data)
	if err != nil {
		return err
	}
	if v <= 0 {
		return ErrInvalidTimestamp
	}
	t.us = UtcMicros(v)
	return nil
}

func (t AvailableTs) MarshalJSON() ([]byte, error) { return json.Marshal(int64(t.us)) }
func (t *AvailableTs) UnmarshalJSON(data []byte) error {
	v, err := unmarshalMicros(data)
	if err != nil {
		return err
	}
	if v <= 0 {
		return ErrInvalidTimestamp
	}
	t.us = UtcMicros(v)
	return nil
}

func (t ReceivedTs) MarshalJSON() ([]byte, error) { return json.Marshal(int64(t.us)) }
func (t *ReceivedTs) UnmarshalJSON(data []byte) error {
	v, err := unmarshalMicros(data)
	if err != nil {
		return err
	}
	if v < 0 {
		return ErrInvalidTimestamp
	}
	t.us = UtcMicros(v)
	return nil
}

func (t DecisionTime) MarshalJSON() ([]byte, error) { return json.Marshal(int64(t.us)) }
func (t *DecisionTime) UnmarshalJSON(data []byte) error {
	v, err := unmarshalMicros(data)
	if err != nil {
		return err
	}
	if v < 0 {
		return ErrInvalidTimestamp
	}
	t.us = UtcMicros(v)
	return nil
}
