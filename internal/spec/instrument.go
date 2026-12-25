package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("spec: trailing JSON data")
	}
	return nil
}

type instrumentsFile struct {
	SchemaVersion int              `json:"schema_version"`
	Instruments   []InstrumentSpec `json:"instruments"`
}

type InstrumentSpec struct {
	InstrumentID       InstrumentID              `json:"instrument_id"`
	Board              Board                     `json:"board"`
	AssetClass         AssetClass                `json:"asset_class"`
	UnderlyingCode     string                    `json:"underlying_code"`
	AllowFractionalQty bool                      `json:"allow_fractional_qty"`
	CorpActions        []timeline.CorpActionKind `json:"corp_actions"`
	BaseCurrency       AssetID                   `json:"base_currency"`
}

func isKRXWildcard(id InstrumentID, board Board) bool {
	if id.VenueID != VenueIDKRX || id.NativeSymbol != "*" {
		return false
	}
	if id.MarketType == MarketEquity {
		return board == BoardKOSPI || board == BoardKOSDAQ
	}
	if id.MarketType == MarketETF {
		return board == BoardETF
	}
	return false
}

func isKRX6CharSymbol(sym string) bool {
	if len(sym) != 6 {
		return false
	}
	for i := 0; i < len(sym); i++ {
		c := sym[i]
		isDigit := c >= '0' && c <= '9'
		isUpper := c >= 'A' && c <= 'Z'
		if !isDigit && !isUpper {
			return false
		}
	}
	return true
}

func validateInstrumentSpec(s InstrumentSpec) error {
	if err := s.InstrumentID.Validate(); err != nil {
		return err
	}
	if !s.Board.Valid() {
		return fmt.Errorf("spec: invalid board %q for %s", s.Board, s.InstrumentID)
	}
	if !s.AssetClass.Valid() {
		return fmt.Errorf("spec: invalid asset_class %q for %s", s.AssetClass, s.InstrumentID)
	}
	if s.InstrumentID.NativeSymbol == "*" && !isKRXWildcard(s.InstrumentID, s.Board) {
		return fmt.Errorf("spec: wildcard instrument %s with board %s is forbidden", s.InstrumentID, s.Board)
	}
	if s.UnderlyingCode == "" {
		return fmt.Errorf("spec: empty underlying_code for %s", s.InstrumentID)
	}
	if s.BaseCurrency == "" {
		return fmt.Errorf("spec: empty base_currency for %s", s.InstrumentID)
	}
	for _, ca := range s.CorpActions {
		if !ca.Valid() {
			return fmt.Errorf("spec: invalid corp_action %d for %s", ca, s.InstrumentID)
		}
	}
	return nil
}
