package spec

type CorrelationEnvelope struct {
	Realm          Realm        `json:"realm"`
	SleeveID       string       `json:"sleeve_id"`
	InstrumentID   InstrumentID `json:"instrument_id"`
	DecisionTimeUs int64        `json:"decision_time_us"`
	IntentID       string       `json:"intent_id"`
	ClientOrderID  string       `json:"client_order_id"`
	VenueOrderID   string       `json:"venue_order_id"`
	VenueFillID    string       `json:"venue_fill_id,omitempty"`
	JournalEntryID string       `json:"journal_entry_id,omitempty"`
}
