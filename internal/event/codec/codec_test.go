package codec

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type adminStubDetail struct{}

func (adminStubDetail) DisclosureFamily() event.Family { return event.FamilyAdmin }

type unknownStubDetail struct{}

func (unknownStubDetail) DisclosureFamily() event.Family { return event.Family("custom") }

func mustInt128(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func TestDisclosureFamilyAndParseDisclosure(t *testing.T) {
	cases := []struct {
		reportName string
		wantFam    event.Family
		wantOK     bool
	}{
		{"공개매수신고서", event.FamilyTender, true},
		{"공개매수결과보고서", event.FamilyTender, true},
		{"주요사항보고서(유상증자결정)", event.FamilyRights, true},
		{"주요사항보고서(자기주식취득결정)", event.FamilyBuyback, true},
		{"단일판매ㆍ공급계약체결", event.FamilyContract, true},
		{"주식등의대량보유상황보고서(일반)", event.FamilyOwnership, true},
		{"주요사항보고서(전환사채권발행결정)", event.FamilyMezzanine, true},
		{"현금ㆍ현물배당결정", event.FamilyGovernance, true},
		{"[첨부정정]공개매수신고서", "", false},
		{"미등록보고서", "", false},
	}
	for _, tc := range cases {
		gotFam, gotOK := DisclosureFamily(tc.reportName)
		if gotFam != tc.wantFam || gotOK != tc.wantOK {
			t.Fatalf("DisclosureFamily(%q) = (%q, %v), want (%q, %v)", tc.reportName, gotFam, gotOK, tc.wantFam, tc.wantOK)
		}
	}

	if _, err := ParseDisclosure(event.DisclosureInput{
		RceptNo:    "20260401000001",
		RceptDt:    "20260401",
		StockCode:  "005930",
		ReportName: "공개매수신고서",
		PlainText:  "관련 내용 없음",
	}); !errors.Is(err, ErrInvalidDisclosure) {
		t.Fatalf("expected ErrInvalidDisclosure for malformed tender offer, got %v", err)
	}

	if _, err := ParseDisclosure(event.DisclosureInput{
		RceptNo:    "20260401000002",
		RceptDt:    "20260401",
		StockCode:  "005930",
		ReportName: "공개매수결과보고서",
		PlainText:  "관련 내용 없음",
	}); !errors.Is(err, ErrInvalidDisclosure) {
		t.Fatalf("expected ErrInvalidDisclosure for malformed tender result, got %v", err)
	}

	if _, err := ParseDisclosure(event.DisclosureInput{
		RceptNo:    "20260401000003",
		RceptDt:    "20260401",
		StockCode:  "005930",
		ReportName: "알수없는공시",
		PlainText:  "본문",
	}); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("expected ErrUnsupportedDisclosureFamily, got %v", err)
	}
}

func TestEncodeDecodeRoundTripAllFamiliesAndRejectsAdmin(t *testing.T) {
	allot, err := fixed.ParseInt128("0.3456789123")
	if err != nil {
		t.Fatal(err)
	}
	dt := timeline.MakeDate(2026, time.April, 1)
	samples := []struct {
		subKind uint16
		detail  event.DisclosureDetail
	}{
		{SubKindTenderOffer, tender.OfferDoc{RceptNo: "20260401000001", RceptDate: dt, StockCode: "005930", OfferPrice: mustInt128(15_000), TargetShares: mustInt128(1_000_000), TargetPctBps: fixed.MustBps(2500), IsCash: true, Condition: tender.ConditionUnconditionalFull}},
		{SubKindTenderResult, tender.ResultDoc{RceptNo: "20260401000002", RceptDate: dt, StockCode: "005930", OfferPrice: mustInt128(15_000), TargetShares: mustInt128(1_000_000), TenderedShares: mustInt128(800_000), BoughtShares: mustInt128(800_000)}},
		{SubKindRights, rights.RightsOfferingDoc{RceptNo: "20260401000003", RceptDate: dt, StockCode: "005930", Method: rights.MethodShareholderAllotment, NewShares: mustInt128(5_000_000), IssuePrice: mustInt128(7_000), AllotRatio: allot, DiscountBps: fixed.NewSignedBps(2000)}},
		{SubKindBuyback, buyback.Doc{RceptNo: "20260401000004", RceptDate: dt, StockCode: "005930", Action: buyback.ActionAcquire, Shares: 1_000_000, AmountKRW: 100_000_000_000}},
		{SubKindMezzanine, mezzanine.Doc{RceptNo: "20260401000005", RceptDate: dt, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventIssue, PrincipalKRW: 10_000_000_000, ConversionPrice: 5_000, FloorRefixBps: fixed.MustBps(7000)}},
		{SubKindOwnership, ownership.Doc{RceptNo: "20260401000006", RceptDate: dt, StockCode: "005930", Kind: ownership.KindMajor5, Purpose: ownership.PurposeManagement, PrevRatioBps: fixed.MustBps(490), CurrRatioBps: fixed.MustBps(615), DeltaShares: 120_000, IsOnMarketBuy: true}},
		{SubKindContract, contract.Doc{RceptNo: "20260401000007", RceptDate: dt, StockCode: "012450", ContractAmountKRW: 250_000_000_000, PrevSalesKRW: 100_000_000_000, HasPrevSales: true, SalesRatioBps: fixed.NewSignedBps(25000)}},
		{SubKindGovernance, governance.Doc{RceptNo: "20260401000008", RceptDate: dt, StockCode: "005930", Kind: governance.EventDividend, DPS: 1500, RecordDate: dt}},
		{SubKindQuarantined, event.QuarantinedDisclosure{Family: event.FamilyBuyback, RceptNo: "20260401000009", UnreadFields: []string{"amount", "shares"}}},
	}

	for _, tc := range samples {
		subKind, raw, err := EncodeDisclosure(tc.detail)
		if err != nil {
			t.Fatalf("EncodeDisclosure(%T): %v", tc.detail, err)
		}
		if subKind != tc.subKind {
			t.Fatalf("EncodeDisclosure(%T) subKind = %d, want %d", tc.detail, subKind, tc.subKind)
		}
		decoded, err := DecodeDisclosure(timeline.DisclosureMeta{RceptNo: "test", SubKind: subKind}, raw)
		if err != nil {
			t.Fatalf("DecodeDisclosure(%d): %v", subKind, err)
		}
		if !detailsEqual(t, decoded, tc.detail) {
			t.Fatalf("round-trip mismatch for sub_kind %d:\ngot:  %#v\nwant: %#v", subKind, decoded, tc.detail)
		}
	}

	if _, err := DecodeDisclosure(timeline.DisclosureMeta{RceptNo: "20260401000010", SubKind: SubKindAdmin}, []byte(`{}`)); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("sub_kind 8 must return ErrUnsupportedDisclosureFamily, got %v", err)
	}
	if _, err := DecodeDisclosure(timeline.DisclosureMeta{RceptNo: "20260401000011", SubKind: 99}, []byte(`{}`)); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("unknown sub_kind must return ErrUnsupportedDisclosureFamily, got %v", err)
	}
	if _, _, err := EncodeDisclosure(adminStubDetail{}); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("admin detail must return ErrUnsupportedDisclosureFamily, got %v", err)
	}
	if _, _, err := EncodeDisclosure(unknownStubDetail{}); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("unknown detail must return ErrUnsupportedDisclosureFamily, got %v", err)
	}
	if _, _, err := EncodeDisclosure((*buyback.Doc)(nil)); !errors.Is(err, ErrUnsupportedDisclosureFamily) {
		t.Fatalf("nil pointer detail must return ErrUnsupportedDisclosureFamily, got %v", err)
	}
	if _, err := DecodeDisclosure(timeline.DisclosureMeta{SubKind: SubKindBuyback}, []byte(`{"unknown_field":1}`)); err == nil {
		t.Fatalf("expected strict JSON decode error on unknown field")
	}
	if _, err := DecodeDisclosure(timeline.DisclosureMeta{SubKind: SubKindBuyback}, []byte(`{"RceptNo":"1"} {}`)); err == nil {
		t.Fatalf("expected trailing JSON decode error")
	}
}

func TestToDisclosureFactAndQuarantineUnreadFields(t *testing.T) {
	krxCal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseDisclosure(event.DisclosureInput{
		RceptNo:    "20260401000001",
		RceptDt:    "20260401",
		StockCode:  "005930",
		CorpName:   "삼성전자",
		ReportName: "단일판매ㆍ공급계약체결",
		PlainText:  "단위: 백만원\n계약금액 150,000\n최근매출액 1,000,000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.AvailableTs != 0 {
		t.Fatalf("parser must leave AvailableTs=0, got %d", parsed.AvailableTs)
	}

	fact, err := ToDisclosureFact(parsed, 42, krxCal, 7)
	if err != nil {
		t.Fatal(err)
	}
	closeUs := krxCal.SessionCloseMicros(parsed.EventDate)
	if fact.TS.SourceAvailable != closeUs || fact.TS.SourceEvent != closeUs || fact.TS.LocalReceived != closeUs || fact.TS.IngestSeq != 7 {
		t.Fatalf("unexpected timestamps: %+v close=%d", fact.TS, closeUs)
	}
	if fact.InstrumentKey != 42 || fact.Kind != timeline.FactDisclosure {
		t.Fatalf("unexpected key/kind: key=%d kind=%s", fact.InstrumentKey, fact.Kind)
	}
	meta, ok := fact.DisclosureMeta()
	if !ok || meta.SubKind != SubKindContract || meta.RceptNo != "20260401000001" {
		t.Fatalf("unexpected meta: %+v ok=%v", meta, ok)
	}
	rawJSON, ok := fact.DisclosureJSON()
	if !ok {
		t.Fatal("expected disclosure JSON")
	}
	decoded, err := DecodeDisclosure(meta, rawJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !detailsEqual(t, decoded, parsed.Detail) {
		t.Fatalf("fact round-trip mismatch:\ngot:  %#v\nwant: %#v", decoded, parsed.Detail)
	}

	intraday := parsed
	intraday.AvailableTs = closeUs - 3_600_000_000
	intradayFact, err := ToDisclosureFact(intraday, 42, krxCal, 8)
	if err != nil {
		t.Fatal(err)
	}
	if intradayFact.TS.SourceAvailable != intraday.AvailableTs || intradayFact.TS.SourceEvent != intraday.AvailableTs {
		t.Fatalf("intraday SourceEvent must clamp <= SourceAvailable, got %+v", intradayFact.TS)
	}

	qDoc, err := ParseDisclosure(event.DisclosureInput{
		RceptNo:    "20260401000099",
		RceptDt:    "20260401",
		StockCode:  "005930",
		ReportName: "주요사항보고서(자기주식취득결정)",
		PlainText:  "본문 누락",
	})
	if err != nil {
		t.Fatal(err)
	}
	qDoc.Unread = "shares,amount,shares"
	qFact, err := ToDisclosureFact(qDoc, 42, krxCal, 9)
	if err != nil {
		t.Fatal(err)
	}
	qMeta, _ := qFact.DisclosureMeta()
	if qMeta.SubKind != SubKindQuarantined {
		t.Fatalf("quarantined subKind got %d want %d", qMeta.SubKind, SubKindQuarantined)
	}
	qRaw, _ := qFact.DisclosureJSON()
	qDecoded, err := DecodeDisclosure(qMeta, qRaw)
	if err != nil {
		t.Fatal(err)
	}
	qVal, ok := qDecoded.(event.QuarantinedDisclosure)
	if !ok || !slices.Equal(qVal.UnreadFields, []string{"amount", "shares"}) {
		t.Fatalf("unexpected quarantined payload: %#v", qDecoded)
	}

	if _, err := ToDisclosureFact(parsed, 42, nil, 1); !errors.Is(err, ErrInvalidDisclosure) {
		t.Fatalf("nil calendar must fail, got %v", err)
	}
}

func TestValidateSupersedesChain(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.April, 1)
	d2 := timeline.MakeDate(2026, time.April, 2)
	d3 := timeline.MakeDate(2026, time.April, 3)

	valid := []event.ParsedDisclosure{
		{Family: event.FamilyTender, RceptNo: "20260401000001", StockCode: "005930", EventDate: d1},
		{Family: event.FamilyTender, RceptNo: "20260402000002", Supersedes: "20260401000001", StockCode: "005930", EventDate: d2},
		{Family: event.FamilyTender, RceptNo: "20260403000003", Supersedes: "20260402000002", StockCode: "005930", EventDate: d3},
	}
	if err := ValidateSupersedesChain(valid); err != nil {
		t.Fatalf("expected valid chain, got %v", err)
	}

	invalidCases := []struct {
		name string
		docs []event.ParsedDisclosure
	}{
		{"empty_rcept", []event.ParsedDisclosure{{Family: event.FamilyTender, RceptNo: ""}}},
		{"duplicate", []event.ParsedDisclosure{{RceptNo: "20260401000001"}, {RceptNo: "20260401000001"}}},
		{"self_ref", []event.ParsedDisclosure{{RceptNo: "20260401000001", Supersedes: "20260401000001"}}},
		{"newer_parent", []event.ParsedDisclosure{{RceptNo: "20260401000001", Supersedes: "20260402000001"}}},
		{"cross_symbol", []event.ParsedDisclosure{
			{Family: event.FamilyTender, RceptNo: "20260401000001", StockCode: "005930", EventDate: d1},
			{Family: event.FamilyTender, RceptNo: "20260402000002", Supersedes: "20260401000001", StockCode: "000660", EventDate: d2},
		}},
		{"cross_family", []event.ParsedDisclosure{
			{Family: event.FamilyTender, RceptNo: "20260401000001", StockCode: "005930", EventDate: d1},
			{Family: event.FamilyRights, RceptNo: "20260402000002", Supersedes: "20260401000001", StockCode: "005930", EventDate: d2},
		}},
		{"acausal_ts", []event.ParsedDisclosure{
			{Family: event.FamilyTender, RceptNo: "20260401000001", StockCode: "005930", AvailableTs: 200},
			{Family: event.FamilyTender, RceptNo: "20260402000002", Supersedes: "20260401000001", StockCode: "005930", AvailableTs: 100},
		}},
		{"acausal_date", []event.ParsedDisclosure{
			{Family: event.FamilyTender, RceptNo: "20260401000001", StockCode: "005930", EventDate: d2},
			{Family: event.FamilyTender, RceptNo: "20260402000002", Supersedes: "20260401000001", StockCode: "005930", EventDate: d1},
		}},
	}
	for _, tc := range invalidCases {
		if err := ValidateSupersedesChain(tc.docs); !errors.Is(err, ErrInvalidSupersedesChain) {
			t.Fatalf("%s: expected ErrInvalidSupersedesChain, got %v", tc.name, err)
		}
	}
}

func detailsEqual(t *testing.T, a, b event.DisclosureDetail) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return a.DisclosureFamily() == b.DisclosureFamily() && bytes.Equal(ja, jb)
}
