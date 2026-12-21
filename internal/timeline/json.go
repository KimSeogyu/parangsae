package timeline

import (
	"encoding/json"
)

func (d Date) MarshalJSON() ([]byte, error) {
	if d.IsZero() {
		return json.Marshal("")
	}
	return json.Marshal(d.ISO())
}

func (d *Date) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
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

func (t EventTs) MarshalJSON() ([]byte, error) { return json.Marshal(int64(t.us)) }
func (t *EventTs) UnmarshalJSON(data []byte) error {
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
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
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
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
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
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
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v < 0 {
		return ErrInvalidTimestamp
	}
	t.us = UtcMicros(v)
	return nil
}
