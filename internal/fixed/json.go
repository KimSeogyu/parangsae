package fixed

import (
	"bytes"
	"encoding/json"
)

func marshalDecimal(ticks int64) ([]byte, error) {
	return json.Marshal(FormatDecimal(ticks))
}

func unmarshalDecimal(data []byte, nonNeg bool) (int64, error) {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, err
	}
	v, err := ParseDecimal(raw)
	if err != nil {
		return 0, err
	}
	if nonNeg && v < 0 {
		return 0, ErrNegative
	}
	return v, nil
}

func (p Price) MarshalJSON() ([]byte, error) { return marshalDecimal(p.ticks) }
func (p *Price) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, true)
	if err != nil {
		return err
	}
	p.ticks = v
	return nil
}

func (q Qty) MarshalJSON() ([]byte, error) { return marshalDecimal(q.ticks) }
func (q *Qty) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, true)
	if err != nil {
		return err
	}
	q.ticks = v
	return nil
}

func (n Notional) MarshalJSON() ([]byte, error) { return marshalDecimal(n.ticks) }
func (n *Notional) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, true)
	if err != nil {
		return err
	}
	n.ticks = v
	return nil
}

func (s SignedQty) MarshalJSON() ([]byte, error) { return marshalDecimal(s.ticks) }
func (s *SignedQty) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, false)
	if err != nil {
		return err
	}
	s.ticks = v
	return nil
}

func (c Cash) MarshalJSON() ([]byte, error) { return marshalDecimal(c.ticks) }
func (c *Cash) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, false)
	if err != nil {
		return err
	}
	c.ticks = v
	return nil
}

func (r Ratio) MarshalJSON() ([]byte, error) { return marshalDecimal(r.ticks) }
func (r *Ratio) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	v, err := unmarshalDecimal(data, false)
	if err != nil {
		return err
	}
	r.ticks = v
	return nil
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
	if v < 0 {
		return ErrNegative
	}
	b.ticks = v
	return nil
}
