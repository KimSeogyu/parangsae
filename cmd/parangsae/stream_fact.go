package main

import (
	"fmt"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/contract"
	"parangsae/internal/event/governance"
	"parangsae/internal/event/mezzanine"
	"parangsae/internal/event/ownership"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var streamDisclosureParsers = []event.Parser{
	tender.Parser{},
	rights.Parser{},
	buyback.Parser{},
	contract.Parser{},
	ownership.Parser{},
	mezzanine.Parser{},
	governance.Parser{},
}

type streamDiscOwner struct {
	symbol string
	family event.Family
}

type streamFactContext struct {
	discIdx      *pit.DisclosureIndex
	discOwners   map[string]streamDiscOwner
	discChildren map[string][]string
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
}

func newStreamFactContext() *streamFactContext {
	return &streamFactContext{
		discIdx:      pit.NewDisclosureIndex(),
		discOwners:   make(map[string]streamDiscOwner),
		discChildren: make(map[string][]string),
		fundIdx:      pit.NewFundamentalIndex(),
		seriesIdx:    pit.NewSeriesIndex(),
	}
}

func validateParsedDisclosureDetail(detail any) error {
	if handled, err := validateTenderOrRightsDetail(detail); handled {
		return err
	}
	switch doc := detail.(type) {
	case buyback.Doc:
		if doc.Action == "" {
			return fmt.Errorf("malformed buyback disclosure %s", doc.RceptNo)
		}
		return nil
	case contract.Doc:
		if doc.ContractAmountKRW == 0 && !doc.IsTerminated {
			return fmt.Errorf("malformed contract disclosure %s", doc.RceptNo)
		}
		return nil
	case ownership.Doc:
		if doc.Kind == "" {
			return fmt.Errorf("malformed ownership disclosure %s", doc.RceptNo)
		}
		return nil
	case mezzanine.Doc:
		if doc.Bond == "" || doc.Kind == "" {
			return fmt.Errorf("malformed mezzanine disclosure %s", doc.RceptNo)
		}
		return nil
	case governance.Doc:
		if doc.Kind == "" {
			return fmt.Errorf("malformed governance disclosure %s", doc.RceptNo)
		}
		return nil
	default:
		return fmt.Errorf("unexpected parsed disclosure detail %T", detail)
	}
}

func validateSupersedesRef(rceptNo, supersedes string) error {
	if supersedes == "" {
		return nil
	}
	if err := opendart.ValidateRceptNo(supersedes); err != nil {
		return err
	}
	if supersedes == rceptNo {
		return fmt.Errorf("%w: self-reference %s", pit.ErrSupersedesCycle, rceptNo)
	}
	if supersedes > rceptNo {
		return fmt.Errorf("disclosure %s supersedes newer rcept_no %s", rceptNo, supersedes)
	}
	return nil
}

func checkOwnerMatch(childRcept string, child streamDiscOwner, parentRcept string, parent streamDiscOwner) error {
	if child.symbol != parent.symbol {
		return fmt.Errorf("disclosure %s (%s) cannot supersede cross-symbol %s (%s)", childRcept, child.symbol, parentRcept, parent.symbol)
	}
	if child.family != parent.family {
		return fmt.Errorf("disclosure %s (%s) cannot supersede cross-family %s (%s)", childRcept, child.family, parentRcept, parent.family)
	}
	return nil
}

func (fctx *streamFactContext) validateDisclosureOwners(rec StreamRecord, effSupersedes string) error {
	d := rec.Disclosure
	self := streamDiscOwner{symbol: rec.Symbol, family: d.Family}
	if parent, exists := fctx.discOwners[effSupersedes]; effSupersedes != "" && exists {
		if err := checkOwnerMatch(d.RceptNo, self, effSupersedes, parent); err != nil {
			return err
		}
	}
	for _, childRcept := range fctx.discChildren[d.RceptNo] {
		if err := checkOwnerMatch(childRcept, fctx.discOwners[childRcept], d.RceptNo, self); err != nil {
			return err
		}
	}
	return nil
}

func validateDisclosureTimestamps(rec StreamRecord) error {
	d := rec.Disclosure
	if timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
		return fmt.Errorf("disclosure %s event_ts (%d) mismatches date %s", d.RceptNo, rec.EventTs.Micros(), rec.Date.ISO())
	}
	if len(d.RceptNo) != 14 || rec.Date.Compact() != d.RceptNo[:8] {
		return fmt.Errorf("disclosure %s date %s mismatches rcept_no prefix", d.RceptNo, rec.Date.ISO())
	}
	if rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
		return fmt.Errorf("disclosure %s available_ts (%d) precedes date %s", d.RceptNo, rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	return nil
}

func validateDisclosureHeader(rec StreamRecord) error {
	d := rec.Disclosure
	if d == nil || rec.payloadCount() != 1 {
		return fmt.Errorf("kind \"disclosure\" requires only disclosure payload")
	}
	if rec.Market != "" {
		if _, err := ParseMarket(rec.Market); err != nil {
			return err
		}
	}
	if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
		return err
	}
	if err := opendart.ValidateRceptNo(d.RceptNo); err != nil {
		return err
	}
	if err := validateDisclosureTimestamps(rec); err != nil {
		return err
	}
	if d.CorpCode != "" {
		if err := opendart.ValidateCorpCode(d.CorpCode); err != nil {
			return err
		}
	}
	if err := validateSupersedesRef(d.RceptNo, d.Supersedes); err != nil {
		return err
	}
	if strings.TrimSpace(d.ReportName) == "" {
		return fmt.Errorf("disclosure %s: empty report_name", d.RceptNo)
	}
	if strings.TrimSpace(d.PlainText) == "" {
		return fmt.Errorf("disclosure %s: empty plain_text", d.RceptNo)
	}
	return nil
}

func findStreamDisclosureParser(family event.Family) event.Parser {
	for _, p := range streamDisclosureParsers {
		if p.Family() == family {
			return p
		}
	}
	return nil
}

func disclosureRecordToFact(rec StreamRecord, ts timeline.Timestamps, seq uint64, fctx *streamFactContext) (timeline.Fact, error) {
	if err := validateDisclosureHeader(rec); err != nil {
		return timeline.Fact{}, err
	}
	d := rec.Disclosure
	matchedParser := findStreamDisclosureParser(d.Family)
	if matchedParser == nil {
		return timeline.Fact{}, fmt.Errorf("disclosure %s: unsupported family %q", d.RceptNo, d.Family)
	}
	if !matchedParser.Matches(d.ReportName) {
		return timeline.Fact{}, fmt.Errorf("disclosure %s: report_name %q does not match %s family", d.RceptNo, d.ReportName, d.Family)
	}
	parsed, err := matchedParser.Parse(event.DisclosureInput{
		RceptNo: d.RceptNo, RceptDt: rec.Date.ISO(), StockCode: rec.Symbol,
		CorpName: d.CorpName, ReportName: d.ReportName, PlainText: d.PlainText,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := validateParsedDisclosureDetail(parsed.Detail); err != nil {
		return timeline.Fact{}, err
	}
	effSupersedes := d.Supersedes
	if effSupersedes == "" && parsed.Supersedes != "" {
		if err := validateSupersedesRef(d.RceptNo, parsed.Supersedes); err != nil {
			return timeline.Fact{}, err
		}
		effSupersedes = parsed.Supersedes
	}
	if err := fctx.validateDisclosureOwners(rec, effSupersedes); err != nil {
		return timeline.Fact{}, err
	}
	discRec := pit.DisclosureRecord{
		RceptNo: d.RceptNo, Supersedes: effSupersedes, StockCode: rec.Symbol,
		ReportName: d.ReportName, EventTs: rec.EventTs, AvailableTs: rec.AvailableTs, Payload: parsed.Detail,
	}
	if err := fctx.discIdx.Add(discRec); err != nil {
		return timeline.Fact{}, err
	}
	fctx.discOwners[d.RceptNo] = streamDiscOwner{symbol: rec.Symbol, family: d.Family}
	if effSupersedes != "" {
		fctx.discChildren[effSupersedes] = append(fctx.discChildren[effSupersedes], d.RceptNo)
	}
	return timeline.Fact{TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactDisclosure, Payload: discRec}, nil
}
