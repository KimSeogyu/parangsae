package data

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	inttimeline "github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/timeline"
)

const (
	maxImportBytes int64 = 64 << 20
	microsPerSec   int64 = 1_000_000
	microsPerMilli int64 = 1_000
)

func readBoundedText(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxImportBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(raw)) > maxImportBytes {
		return "", fmt.Errorf("%w: input exceeds %d bytes", ErrInvalidCSV, maxImportBytes)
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

func parseDecimalString(raw string) (int64, error) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if s == "" {
		return 0, fixed.ErrInvalidText
	}
	expIdx := strings.IndexAny(s, "eE")
	if expIdx < 0 {
		return fixed.ParseDecimal(s)
	}
	return parseScientificDecimal(s[:expIdx], s[expIdx+1:])
}

func parseScientificDecimal(mantissa, expStr string) (int64, error) {
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp < -18 || exp > 18 {
		return 0, fmt.Errorf("%w: invalid exponent %q", fixed.ErrInvalidText, expStr)
	}
	neg := false
	if strings.HasPrefix(mantissa, "-") {
		neg = true
		mantissa = mantissa[1:]
	} else if strings.HasPrefix(mantissa, "+") {
		mantissa = mantissa[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if hasDot && strings.Contains(fracPart, ".") {
		return 0, fixed.ErrInvalidText
	}
	combined := intPart + fracPart
	if combined == "" {
		return 0, fixed.ErrInvalidText
	}
	val, err := strconv.ParseInt(combined, 10, 64)
	if err != nil {
		return 0, err
	}
	if neg {
		val = -val
	}
	shift := 8 + exp - int64(len(fracPart))
	return applyPow10Shift(val, shift)
}

func applyPow10Shift(val, shift int64) (int64, error) {
	for shift > 0 {
		var err error
		val, err = fixed.CheckedMul(val, 10)
		if err != nil {
			return 0, err
		}
		shift--
	}
	for shift < 0 {
		val /= 10
		shift++
	}
	return val, nil
}

func parsePriceDecimal(raw string) (fixed.Price, error) {
	ticks, err := parseDecimalString(raw)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(ticks)
}

func parseQtyDecimal(raw string) (fixed.Qty, error) {
	ticks, err := parseDecimalString(raw)
	if err != nil {
		return fixed.Qty{}, err
	}
	return fixed.NewQty(ticks)
}

func normalizeEpochMicros(raw int64) (timeline.UtcMicros, error) {
	if raw <= 0 {
		return 0, timeline.ErrInvalidTimestamp
	}
	switch {
	case raw < 100_000_000_000:
		v, err := fixed.CheckedMul(raw, microsPerSec)
		if err != nil {
			return 0, err
		}
		return timeline.UtcMicros(v), nil
	case raw < 100_000_000_000_000:
		v, err := fixed.CheckedMul(raw, microsPerMilli)
		if err != nil {
			return 0, err
		}
		return timeline.UtcMicros(v), nil
	default:
		return timeline.UtcMicros(raw), nil
	}
}

func marketCloseMicros(dt timeline.Date, market instrument.Market) timeline.UtcMicros {
	switch market {
	case instrument.MarketUS:
		return dt.USMarketCloseMicros()
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return timeline.UtcMicros(dt.AddDays(1).TimeUTC().UnixMicro() - 1)
	default:
		return dt.KSTMarketCloseMicros()
	}
}

func dateForMarketMicros(us timeline.UtcMicros, market instrument.Market) timeline.Date {
	switch market {
	case instrument.MarketUS:
		return timeline.DateFromNYMicros(us)
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return inttimeline.DateFromUTCMicros(us)
	default:
		return timeline.DateFromKSTMicros(us)
	}
}

func parseBarTimestamp(raw string, market instrument.Market) (timeline.Date, timeline.UtcMicros, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.Date{}, 0, timeline.ErrInvalidDate
	}
	if dt, ok := tryParseSessionDate(s); ok {
		return dt, marketCloseMicros(dt, market), nil
	}
	if epoch, err := strconv.ParseInt(s, 10, 64); err == nil {
		us, err := normalizeEpochMicros(epoch)
		if err != nil {
			return timeline.Date{}, 0, err
		}
		return dateForMarketMicros(us, market), us, nil
	}
	return parseFormattedTimestamp(s, market)
}

func tryParseSessionDate(s string) (timeline.Date, bool) {
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, true
	}
	norm := strings.NewReplacer("/", "-", ".", "-").Replace(s)
	if dt, err := timeline.ParseDate(norm); err == nil {
		return dt, true
	}
	return timeline.Date{}, false
}

func parseFormattedTimestamp(s string, market instrument.Market) (timeline.Date, timeline.UtcMicros, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		t, err := time.Parse(layout, s)
		if err != nil {
			continue
		}
		utc := t.UTC()
		if utc.Hour() == 0 && utc.Minute() == 0 && utc.Second() == 0 && utc.Nanosecond() == 0 {
			dt := timeline.MakeDate(utc.Year(), utc.Month(), utc.Day())
			return dt, marketCloseMicros(dt, market), nil
		}
		us := timeline.UtcMicros(utc.UnixMicro())
		return dateForMarketMicros(us, market), us, nil
	}
	return timeline.Date{}, 0, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, s)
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

func buildBarFactsStream(bars []intpit.MarketBar) (*timeline.Stream, error) {
	facts := make([]timeline.Fact, len(bars))
	var prevBySym = make(map[string]fixed.Price)
	for i := range bars {
		b := bars[i]
		if b.PrevClose.IsZero() {
			b.PrevClose = prevBySym[b.Symbol]
		}
		if !b.RawClose.IsZero() {
			prevBySym[b.Symbol] = b.RawClose
		}
		tsMicros := b.BarStartUs
		if tsMicros == 0 {
			tsMicros = marketCloseMicros(b.Date, b.Market)
		}
		b.BarStartUs = 0
		facts[i] = timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(tsMicros),
				Available: timeline.NewAvailableTs(tsMicros),
				Received:  timeline.NewReceivedTs(tsMicros),
			},
			Seq:     uint64(i + 1),
			Symbol:  b.Symbol,
			Kind:    timeline.FactBar,
			Payload: b,
		}
	}
	return timeline.NewStream(facts)
}
