package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func defaultBoardFor(v spec.VenueID, m spec.MarketType) string {
	switch {
	case v == spec.VenueIDUS:
		return string(spec.BoardUS)
	case v == spec.VenueIDBinance && m == spec.MarketSpot:
		return string(spec.BoardSPOT)
	case (v == spec.VenueIDBinance || v == spec.VenueIDHyperliquid) && m == spec.MarketPerp:
		return string(spec.BoardPERP)
	default:
		return ""
	}
}

type importManifestDoc struct {
	BarInterval string            `json:"bar_interval"`
	Inputs      []importInputSpec `json:"inputs"`
}

type importInputSpec struct {
	Source       string `json:"source"`
	Venue        string `json:"venue"`
	MarketType   string `json:"market_type"`
	Board        string `json:"board"`
	Symbol       string `json:"symbol"`
	Input        string `json:"input"`
	IndexInput   string `json:"index_input"`
	Interval     string `json:"interval"`
	From         string `json:"from"`
	To           string `json:"to"`
	YahooBaseURL string `json:"yahoo_base_url"`
	ExplicitIV   bool   `json:"-"`
}

func isValidImportIV(iv string) bool {
	return slices.Contains([]string{"1m", "5m", "15m", "1h", "1d"}, iv)
}

func isBarImportSrc(s string) bool {
	return slices.Contains([]string{"csv", "yahoo-csv", "yahoo-fetch", "binance-kline", "binance-mark-index"}, s)
}

func isNonBarInstSrc(s string) bool {
	return slices.Contains([]string{"binance-funding", "funding-csv", "mark-index-csv"}, s)
}

func validateMetaOnlyImport(e *importInputSpec) (bool, error) {
	if e.Source != "fx-csv" && e.Source != "universe-status-csv" {
		return false, nil
	}
	hasInst := e.Venue != "" || e.MarketType != "" || e.Board != "" || e.Symbol != ""
	hasExtra := e.IndexInput != "" || e.From != "" || e.To != "" || e.YahooBaseURL != "" || e.ExplicitIV
	if hasInst || hasExtra || e.Input == "" {
		return true, fmt.Errorf("%s requires --input and forbids instrument/interval flags", e.Source)
	}
	return true, nil
}

func validateImportInputPaths(e *importInputSpec) error {
	if e.Source == "yahoo-fetch" {
		if e.Input != "" || e.IndexInput != "" || (e.ExplicitIV && e.Interval != "1d") {
			return errors.New("yahoo-fetch forbids --input/--index-input and requires 1d interval")
		}
		return nil
	}
	if e.Source == "binance-mark-index" && (e.Input == "" || e.IndexInput == "") {
		return errors.New("binance-mark-index requires both --input and --index-input")
	}
	if e.Source != "binance-mark-index" && (e.Input == "" || e.IndexInput != "" || e.From != "" || e.To != "" || e.YahooBaseURL != "") {
		return fmt.Errorf("%s requires --input and forbids --index-input/--from/--to/--yahoo-base-url", e.Source)
	}
	return nil
}

func validateBinanceImportEntry(e *importInputSpec) error {
	if !strings.HasPrefix(e.Source, "binance-") {
		return nil
	}
	if e.Venue == "" {
		e.Venue = string(spec.VenueIDBinance)
	}
	if e.Venue != string(spec.VenueIDBinance) || (e.MarketType != string(spec.MarketSpot) && e.MarketType != string(spec.MarketPerp)) {
		return fmt.Errorf("%s requires --venue=BINANCE and --market-type=spot|perp", e.Source)
	}
	if (e.Source == "binance-funding" || e.Source == "binance-mark-index") && e.MarketType != string(spec.MarketPerp) {
		return fmt.Errorf("%s requires --market-type=perp", e.Source)
	}
	return nil
}

func validateImportEntry(e *importInputSpec) error {
	if handled, err := validateMetaOnlyImport(e); handled {
		return err
	}
	if !isBarImportSrc(e.Source) && (!isNonBarInstSrc(e.Source) || e.ExplicitIV) {
		return fmt.Errorf("invalid source/interval %q / %q", e.Source, e.Interval)
	}
	if err := validateBinanceImportEntry(e); err != nil {
		return err
	}
	if e.Source == "funding-csv" && e.MarketType != string(spec.MarketPerp) {
		return fmt.Errorf("funding-csv requires --market-type=perp")
	}
	if e.Board == "" {
		e.Board = defaultBoardFor(spec.VenueID(e.Venue), spec.MarketType(e.MarketType))
	}
	id := spec.InstrumentID{VenueID: spec.VenueID(e.Venue), MarketType: spec.MarketType(e.MarketType), NativeSymbol: e.Symbol}
	if err := id.Validate(); err != nil || !spec.Board(e.Board).Valid() {
		return fmt.Errorf("invalid instrument target %s:%s:%s (%s)", e.Venue, e.MarketType, e.Symbol, e.Board)
	}
	return validateImportInputPaths(e)
}
