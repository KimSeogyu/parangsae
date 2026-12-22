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

type streamFactBuilder struct {
	discIdx      *pit.DisclosureIndex
	discOwners   map[string]streamDiscOwner
	discChildren map[string][]string
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
}

func newStreamFactBuilder() *streamFactBuilder {
	return &streamFactBuilder{
		discIdx:      pit.NewDisclosureIndex(),
		discOwners:   make(map[string]streamDiscOwner),
		discChildren: make(map[string][]string),
		fundIdx:      pit.NewFundamentalIndex(),
		seriesIdx:    pit.NewSeriesIndex(),
	}
}

func (b *streamFactBuilder) commit(it *streamItem, seq uint64) (timeline.Fact, error) {
	if it.err != nil {
		return timeline.Fact{}, it.err
	}
	if err := b.index(it); err != nil {
		return timeline.Fact{}, err
	}
	fact := it.fact
	fact.Seq = seq
	return fact, nil
}

func (b *streamFactBuilder) commitWindow(facts []timeline.Fact, window []streamItem) ([]timeline.Fact, error) {
	for i := range window {
		fact, err := b.commit(&window[i], uint64(len(facts)+1))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", window[i].line, err)
		}
		facts = append(facts, fact)
	}
	return facts, nil
}

func (b *streamFactBuilder) index(it *streamItem) error {
	switch payload := it.fact.Payload.(type) {
	case pit.DisclosureRecord:
		return b.addDisclosure(payload, it.rec.Disclosure.Family)
	case pit.FundamentalRecord:
		return b.fundIdx.Add(payload)
	case pit.SeriesRecord:
		return b.seriesIdx.Add(payload)
	default:
		return nil
	}
}

func (b *streamFactBuilder) addDisclosure(rec pit.DisclosureRecord, family event.Family) error {
	self := streamDiscOwner{symbol: rec.StockCode, family: family}
	if parent, exists := b.discOwners[rec.Supersedes]; rec.Supersedes != "" && exists {
		if err := checkOwnerMatch(rec.RceptNo, self, rec.Supersedes, parent); err != nil {
			return err
		}
	}
	for _, childRcept := range b.discChildren[rec.RceptNo] {
		if err := checkOwnerMatch(childRcept, b.discOwners[childRcept], rec.RceptNo, self); err != nil {
			return err
		}
	}
	if err := b.discIdx.Add(rec); err != nil {
		return err
	}
	b.discOwners[rec.RceptNo] = self
	if rec.Supersedes != "" {
		b.discChildren[rec.Supersedes] = append(b.discChildren[rec.Supersedes], rec.RceptNo)
	}
	return nil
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

func checkDisclosureRecord(rec StreamRecord) (event.Parser, error) {
	if err := validateDisclosureHeader(rec); err != nil {
		return nil, err
	}
	d := rec.Disclosure
	parser := findStreamDisclosureParser(d.Family)
	if parser == nil {
		return nil, fmt.Errorf("disclosure %s: unsupported family %q", d.RceptNo, d.Family)
	}
	if !parser.Matches(d.ReportName) {
		return nil, fmt.Errorf("disclosure %s: report_name %q does not match %s family", d.RceptNo, d.ReportName, d.Family)
	}
	return parser, nil
}

func parseStreamDisclosure(rec StreamRecord, parser event.Parser) (timeline.Fact, error) {
	d := rec.Disclosure
	parsed, err := parser.Parse(event.DisclosureInput{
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
	discRec := pit.DisclosureRecord{
		RceptNo: d.RceptNo, Supersedes: effSupersedes, StockCode: rec.Symbol,
		ReportName: d.ReportName, EventTs: rec.EventTs, AvailableTs: rec.AvailableTs, Payload: parsed.Detail,
	}
	return timeline.Fact{TS: rec.timestamps(), Symbol: rec.Symbol, Kind: timeline.FactDisclosure, Payload: discRec}, nil
}
