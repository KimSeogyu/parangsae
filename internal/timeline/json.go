package timeline

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

var factKindNames = [26]string{
	FactUniverseStatus:          "universe_status",
	FactCorpAction:              "corp_action",
	FactFXRate:                  "fx_rate",
	FactMarkIndex:               "mark_index",
	FactFundingRate:             "funding_rate",
	FactBar:                     "bar",
	FactQuoteL1:                 "quote_l1",
	FactTradeTick:               "trade_tick",
	FactBookL2Snapshot:          "book_l2_snapshot",
	FactBookL2Delta:             "book_l2_delta",
	FactSeries:                  "series",
	FactDisclosure:              "disclosure",
	FactHorizonWatermark:        "horizon_watermark",
	FactOrderDispatched:         "order_dispatched",
	FactOrderBroadcastAccepted:  "order_broadcast_accepted",
	FactCancelBroadcastAccepted: "cancel_broadcast_accepted",
	FactOrderAck:                "order_ack",
	FactOrderReject:             "order_reject",
	FactOrderFill:               "order_fill",
	FactOrderCancel:             "order_cancel",
	FactOrderCancelReject:       "order_cancel_reject",
	FactOrderUnknown:            "order_unknown",
	FactLiquidationOrADL:        "liquidation_or_adl",
	FactExternalOrderSubmitted:  "external_order_submitted",
	FactRiskControlEvent:        "risk_control_event",
}

func (k FactKind) Valid() bool {
	return k >= FactUniverseStatus && k <= FactRiskControlEvent
}

func (k FactKind) String() string {
	if !k.Valid() {
		return ""
	}
	return factKindNames[k]
}

func ParseFactKind(raw string) (FactKind, error) {
	if raw == "" {
		return 0, fmt.Errorf("%w: %q", ErrInvalidFactKind, raw)
	}
	for k := FactUniverseStatus; k <= FactRiskControlEvent; k++ {
		if factKindNames[k] == raw {
			return k, nil
		}
	}
	return 0, fmt.Errorf("%w: %q", ErrInvalidFactKind, raw)
}

func (k FactKind) MarshalText() ([]byte, error) {
	s := k.String()
	if s == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidFactKind, k)
	}
	return []byte(s), nil
}

func (k *FactKind) UnmarshalText(text []byte) error {
	parsed, err := ParseFactKind(string(text))
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}

var metricUnitNames = [8]string{
	UnitKRW:    "KRW",
	UnitUSD:    "USD",
	UnitSHARES: "SHARES",
	UnitBPS:    "BPS",
	UnitRATIO:  "RATIO",
	UnitINDEX:  "INDEX",
	UnitCOUNT:  "COUNT",
}

func (u MetricUnit) Valid() bool {
	return u >= UnitKRW && u <= UnitCOUNT
}

func (u MetricUnit) String() string {
	if !u.Valid() {
		return ""
	}
	return metricUnitNames[u]
}

func ParseMetricUnit(raw string) (MetricUnit, error) {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	if upper == "" {
		return 0, fmt.Errorf("%w: %q", ErrInvalidMetricUnit, raw)
	}
	for u := UnitKRW; u <= UnitCOUNT; u++ {
		if metricUnitNames[u] == upper {
			return u, nil
		}
	}
	return 0, fmt.Errorf("%w: %q", ErrInvalidMetricUnit, raw)
}

func (u MetricUnit) MarshalText() ([]byte, error) {
	s := u.String()
	if s == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidMetricUnit, u)
	}
	return []byte(s), nil
}

func (u *MetricUnit) UnmarshalText(text []byte) error {
	parsed, err := ParseMetricUnit(string(text))
	if err != nil {
		return err
	}
	*u = parsed
	return nil
}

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

func uint64ToSlot(v uint64) fixed.Int128 {
	var b [16]byte
	binary.BigEndian.PutUint64(b[8:16], v)
	return fixed.Int128FromBytes16(b)
}

func slotToUint64(s fixed.Int128) uint64 {
	b := s.Bytes16()
	return binary.BigEndian.Uint64(b[8:16])
}

func cloneBookLevels(src []BookLevel) []BookLevel {
	if src == nil {
		return nil
	}
	cp := make([]BookLevel, len(src))
	copy(cp, src)
	return cp
}

func cloneCorpActionOverride(ov *CorpActionAllocationOverride) *CorpActionAllocationOverride {
	if ov == nil {
		return nil
	}
	cp := *ov
	if ov.ParentNewShares != nil {
		p := *ov.ParentNewShares
		cp.ParentNewShares = &p
	}
	return &cp
}

func cloneCorpActionPayload(p CorpActionPayload) CorpActionPayload {
	p.Override = cloneCorpActionOverride(p.Override)
	return p
}

func cloneControlMeta(m ControlMeta) ControlMeta {
	m.RawJSON = bytes.Clone(m.RawJSON)
	return m
}

func cloneFact(f Fact) Fact {
	if f.aux == nil {
		return f
	}
	cp := *f.aux
	cp.bids = cloneBookLevels(cp.bids)
	cp.asks = cloneBookLevels(cp.asks)
	cp.disclosureJSON = bytes.Clone(cp.disclosureJSON)
	cp.corpAction = cloneCorpActionPayload(cp.corpAction)
	if cp.hasControl {
		cp.control = cloneControlMeta(cp.control)
	}
	f.aux = &cp
	return f
}
