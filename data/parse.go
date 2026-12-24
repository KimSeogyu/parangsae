package data

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

const maxImportBytes int64 = 64 << 20

var errInputTooLarge = fmt.Errorf("%w: input exceeds %d bytes", ErrInvalidCSV, maxImportBytes)

func readBoundedText(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxImportBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(raw)) > maxImportBytes {
		return "", errInputTooLarge
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	if utf8.Valid(raw) {
		return string(raw), nil
	}
	return opendart.DecodeCP949(raw), nil
}

func validateSymbol(sym string) (string, error) {
	s := strings.TrimSpace(sym)
	if len(s) == 0 || len(s) > 32 {
		return "", fmt.Errorf("%w: %q", intinst.ErrInvalidSymbol, sym)
	}
	first := s[0]
	if (first < '0' || first > '9') && (first < 'A' || first > 'Z') {
		return "", fmt.Errorf("%w: %q", intinst.ErrInvalidSymbol, sym)
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		isDigit := ch >= '0' && ch <= '9'
		isUpper := ch >= 'A' && ch <= 'Z'
		if !isDigit && !isUpper && ch != '.' && ch != '_' && ch != '-' {
			return "", fmt.Errorf("%w: %q", intinst.ErrInvalidSymbol, sym)
		}
	}
	return s, nil
}

func validateMarket(m instrument.Market) error {
	_, err := formatMarket(m)
	return err
}

func isValidBarOHLC(bar intpit.MarketBar) bool {
	if bar.RawOpen.IsZero() && bar.RawHigh.IsZero() && bar.RawLow.IsZero() && bar.Volume.IsZero() {
		return true
	}
	if bar.RawOpen.IsZero() || bar.RawHigh.IsZero() || bar.RawLow.IsZero() || bar.RawClose.IsZero() {
		return false
	}
	return bar.RawLow.Ticks() <= bar.RawOpen.Ticks() &&
		bar.RawLow.Ticks() <= bar.RawClose.Ticks() &&
		bar.RawOpen.Ticks() <= bar.RawHigh.Ticks() &&
		bar.RawClose.Ticks() <= bar.RawHigh.Ticks()
}

type sessionCloses struct {
	day    timeline.Date
	prior  fixed.Price
	latest fixed.Price
}

func (c *sessionCloses) before(bar intpit.MarketBar) fixed.Price {
	if bar.Date != c.day {
		c.day, c.prior = bar.Date, c.latest
	}
	if !bar.RawClose.IsZero() {
		c.latest = bar.RawClose
	}
	return c.prior
}

func buildBarFactsStream(rows []parsedBarRow) (*timeline.Stream, error) {
	facts := make([]timeline.Fact, len(rows))
	closes := make(map[string]*sessionCloses)
	for i, row := range rows {
		b := row.bar
		if closes[b.Symbol] == nil {
			closes[b.Symbol] = &sessionCloses{}
		}
		prior := closes[b.Symbol].before(b)
		if b.PrevClose.IsZero() {
			b.PrevClose = prior
		}
		facts[i] = timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(row.ts),
				Available: timeline.NewAvailableTs(row.ts),
				Received:  timeline.NewReceivedTs(row.ts),
			},
			Seq:     uint64(i + 1),
			Symbol:  b.Symbol,
			Kind:    timeline.FactBar,
			Payload: b,
		}
	}
	return timeline.NewStream(facts)
}
