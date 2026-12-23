package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func streamCorpActionLine(provenance string) string {
	return `{"kind":"corp_action","date":"2022-01-27","event_ts":1643241600000000,"available_ts":1643241600000000,"received_ts":1643241600000000,"symbol":"069500","market":"KRX_ETF","corp_action":{"action_kind":"CASH_DIVIDEND","cash_per_share":"59","tax_bps":0` + provenance + "}}\n"
}

func TestStreamDecoderAcceptsOnlyKnownCorpActionProvenance(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"", `,"provenance":"derived"`} {
		if _, _, err := DecodeStreamJSONL(strings.NewReader(streamCorpActionLine(ok))); err != nil {
			t.Fatalf("corp action with provenance field %q must load: %v", ok, err)
		}
	}
	for _, bad := range []string{`,"provenance":"guess"`, `,"provenance":"Derived"`, `,"provenance":" "`} {
		_, _, err := DecodeStreamJSONL(strings.NewReader(streamCorpActionLine(bad)))
		if !errors.Is(err, ledger.ErrInvalidAction) || !strings.Contains(err.Error(), "provenance") {
			t.Fatalf("corp action with provenance field %q must fail with ErrInvalidAction naming provenance, got %v", bad, err)
		}
	}
}
