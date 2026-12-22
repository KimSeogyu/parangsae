package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func parseOptionalMarket(raw string) (instrument.Market, error) {
	if raw == "" {
		return 0, nil
	}
	return ParseMarket(raw)
}

func validateOptionalSymbolForMarket(sym string, mkt instrument.Market) error {
	if instrument.IsKRXExchangeMarket(mkt) {
		return opendart.ValidateKRXSymbol(sym)
	}
	return validateStreamSymbol(sym)
}

func corpActionRecordToFact(rec StreamRecord, ts timeline.Timestamps, seq uint64) (timeline.Fact, error) {
	if rec.CorpAction == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"corp_action\" requires only corp_action payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if mkt == instrument.MarketUS {
		minUs := rec.Date.USMarketOpenMicros()
		if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromNYMicros(rec.EventTs.Micros()) != rec.Date {
			return timeline.Fact{}, fmt.Errorf("corp_action timestamp (%d/%d) mismatches US session date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
		}
	} else {
		minUs := rec.Date.KSTDayStartMicros()
		if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
			return timeline.Fact{}, fmt.Errorf("corp_action timestamp (%d/%d) mismatches KST date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
		}
	}
	if err := validateStreamSymbol(rec.Symbol); err != nil {
		return timeline.Fact{}, err
	}
	ca := rec.CorpAction
	actKind, err := validateCorpActionParams(rec.Symbol, ca)
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactCorpAction,
		Payload: ledger.CorpAction{
			Date: rec.Date, Symbol: rec.Symbol, Market: mkt, Kind: actKind, Num: ca.Num, Den: ca.Den,
			CashPerShare: ca.CashPerShare, TaxBps: ca.TaxBps, EntitlementSymbol: ca.EntitlementSymbol,
		},
	}, nil
}

func fundamentalRecordToFact(rec StreamRecord, ts timeline.Timestamps, seq uint64, fctx *streamFactContext) (timeline.Fact, error) {
	if rec.Fundamental == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"fundamental\" requires only fundamental payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
		return timeline.Fact{}, err
	}
	if timeline.DateFromKSTMicros(rec.AvailableTs.Micros()) != rec.Date {
		return timeline.Fact{}, fmt.Errorf("fundamental available_ts (%d) mismatches KST date %s", rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	sf := rec.Fundamental
	if sf.PeriodEnd.IsZero() || sf.PeriodEnd.Year() < 1990 {
		return timeline.Fact{}, fmt.Errorf("fundamental period_end %s out of valid range", sf.PeriodEnd.ISO())
	}
	if sf.PeriodEnd.After(rec.Date) {
		return timeline.Fact{}, fmt.Errorf("fundamental period_end %s exceeds filing date %s", sf.PeriodEnd.ISO(), rec.Date.ISO())
	}
	if rec.EventTs.Micros() < sf.PeriodEnd.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("fundamental event_ts (%d) precedes period_end %s", rec.EventTs.Micros(), sf.PeriodEnd.ISO())
	}
	normRec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
		Symbol: rec.Symbol, Metric: sf.Metric, PeriodStart: sf.PeriodStart, PeriodEnd: sf.PeriodEnd,
		ReportCode: sf.ReportCode, FilingID: sf.FilingID, Unit: sf.Unit, Value: sf.Value,
		ScaleExp: sf.ScaleExp, AvailableTs: rec.AvailableTs,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := fctx.fundIdx.Add(normRec); err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactFundamental, Payload: normRec}, nil
}

func seriesRecordToFact(rec StreamRecord, ts timeline.Timestamps, seq uint64, fctx *streamFactContext) (timeline.Fact, error) {
	if rec.Series == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"series\" requires only series payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if rec.Symbol != "" {
		if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
			return timeline.Fact{}, err
		}
	}
	if rec.EventTs.Micros() < rec.Date.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("series event_ts (%d) precedes date %s", rec.EventTs.Micros(), rec.Date.ISO())
	}
	if rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("series available_ts (%d) precedes date %s", rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	ss := rec.Series
	normRec, err := pit.ValidateSeriesRecord(pit.SeriesRecord{
		Date: rec.Date, Series: ss.Series, Symbol: rec.Symbol, Unit: ss.Unit,
		Value: ss.Value, ScaleExp: ss.ScaleExp, RevisionID: ss.RevisionID, AvailableTs: rec.AvailableTs,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := fctx.seriesIdx.Add(normRec); err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactSeries, Payload: normRec}, nil
}

func streamRecordToFact(rec StreamRecord, seq uint64, fctx *streamFactContext) (timeline.Fact, error) {
	if rec.Date.IsZero() {
		return timeline.Fact{}, timeline.ErrInvalidDate
	}
	if rec.EventTs.Micros() <= 0 {
		return timeline.Fact{}, timeline.ErrInvalidTimestamp
	}
	if rec.AvailableTs.Micros() < rec.EventTs.Micros() {
		return timeline.Fact{}, timeline.ErrAcausalTimestamp
	}
	if rec.ReceivedTs.Micros() < rec.AvailableTs.Micros() {
		return timeline.Fact{}, fmt.Errorf("received_ts (%d) precedes available_ts (%d)", rec.ReceivedTs.Micros(), rec.AvailableTs.Micros())
	}
	ts := timeline.Timestamps{Event: rec.EventTs, Available: rec.AvailableTs, Received: rec.ReceivedTs}
	switch rec.Kind {
	case "bar":
		return barRecordToFact(rec, ts, seq)
	case "disclosure":
		return disclosureRecordToFact(rec, ts, seq, fctx)
	case "corp_action":
		return corpActionRecordToFact(rec, ts, seq)
	case "fundamental":
		return fundamentalRecordToFact(rec, ts, seq, fctx)
	case "series":
		return seriesRecordToFact(rec, ts, seq, fctx)
	default:
		return timeline.Fact{}, fmt.Errorf("unknown stream record kind %q", rec.Kind)
	}
}

func WriteStreamJSONL(path string, records []StreamRecord) error {
	sorted := make([]StreamRecord, len(records))
	for i, r := range records {
		sorted[i] = fillCanonicalStreamTimestamps(r)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
			return a.AvailableTs.Micros() < b.AvailableTs.Micros()
		}
		if a.EventTs.Micros() != b.EventTs.Micros() {
			return a.EventTs.Micros() < b.EventTs.Micros()
		}
		ra, rb := streamKindRank(a.Kind), streamKindRank(b.Kind)
		if ra != rb {
			return ra < rb
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		return streamRecordDetailKey(a) < streamRecordDetailKey(b)
	})
	fctx := newStreamFactContext()
	var buf bytes.Buffer
	for i, rec := range sorted {
		if _, err := streamRecordToFact(rec, uint64(i+1), fctx); err != nil {
			return fmt.Errorf("record %d: %w", i+1, err)
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("record %d: %w", i+1, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return forward.WriteFileAtomic(path, buf.Bytes(), 0o600)
}

func appendBoundedFrag(buf, frag []byte, maxBytes int) ([]byte, error) {
	if len(buf)+len(frag) > maxBytes {
		return nil, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
	}
	if len(buf) == 0 {
		return frag, nil
	}
	return append(buf, frag...), nil
}

func readBoundedJSONLLine(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil || errors.Is(err, io.EOF) {
			out, sizeErr := appendBoundedFrag(buf, frag, maxBytes)
			if sizeErr != nil {
				return nil, false, sizeErr
			}
			return out, errors.Is(err, io.EOF), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		return nil, false, err
	}
}

func decodeStreamLine(line []byte, seq uint64, fctx *streamFactContext) (timeline.Fact, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var rec StreamRecord
	if err := dec.Decode(&rec); err != nil {
		return timeline.Fact{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return timeline.Fact{}, errors.New("unexpected trailing JSON data")
	}
	return streamRecordToFact(rec, seq, fctx)
}

func DecodeStreamJSONL(r io.Reader) (*timeline.Stream, string, error) {
	h := sha256.New()
	br := bufio.NewReaderSize(io.TeeReader(r, h), 64*1024)
	fctx := newStreamFactContext()
	var facts []timeline.Fact
	lineNo := 0
	for {
		rawLine, atEOF, rErr := readBoundedJSONLLine(br, maxStreamJSONLLineBytes)
		if rErr != nil {
			return nil, "", fmt.Errorf("line %d: %w", lineNo+1, rErr)
		}
		if atEOF && len(rawLine) == 0 {
			break
		}
		lineNo++
		if line := bytes.TrimSpace(rawLine); len(line) != 0 {
			fact, err := decodeStreamLine(line, uint64(len(facts)+1), fctx)
			if err != nil {
				return nil, "", fmt.Errorf("line %d: %w", lineNo, err)
			}
			facts = append(facts, fact)
		}
		if atEOF {
			break
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, "", err
	}
	return stream, hex.EncodeToString(h.Sum(nil)), nil
}

func LoadStreamJSONL(path string) (*timeline.Stream, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	return DecodeStreamJSONL(f)
}
