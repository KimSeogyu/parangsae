package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp8bWon(won int64) string {
	s := fmt.Sprintf("%d", won)
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	return b.String()
}

func wp8bOfferXML(offerWon int64, start, end timeline.Date, preamble string) string {
	return fmt.Sprintf("<DOCUMENT><P>%s현금 공개매수가격 %s원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s</P></DOCUMENT>", preamble, wp8bWon(offerWon), start.ISO(), end.ISO())
}

func wp8bRightsXML(exRights timeline.Date) string {
	recordDate := instrument.AddKRXTradingDays(exRights, 1)
	return fmt.Sprintf("<DOCUMENT><P>신주의 종류와 수 보통주식 1,000,000주 증자방식 주주배정 후 실권주 일반공모 확정발행가액 8,000원 신주배정기준일 %s 1주당 신주배정주식수 0.25</P></DOCUMENT>", recordDate.ISO())
}

type wp8bFiling struct {
	sym      string
	corpCode string
	corpName string
	filed    timeline.Date
	seq      int
	reportNm string
	xml      string
}

func (v *wp8bVenue) addFiling(t *testing.T, f wp8bFiling) opendart.ListItem {
	t.Helper()
	rc := fmt.Sprintf("%s%06d", f.filed.Compact(), f.seq)
	v.mu.Lock()
	v.zips[rc] = makeMockZipXML(t, f.xml)
	v.mu.Unlock()
	return opendart.ListItem{CorpCls: "Y", CorpName: f.corpName, CorpCode: f.corpCode, StockCode: f.sym, ReportNm: f.reportNm, RceptNo: rc, RceptDt: f.filed.Compact()}
}

func newWP8bStrategyRunner(t *testing.T, v *wp8bVenue, f wp8bLiveFiles, strategyName string, parser event.Parser, detailTypes []string) *wp8bClockedRunner {
	t.Helper()
	c := newWP8bClockedRunner(t, v, f)
	c.runner.strategyName = strategyName
	c.runner.parser = parser
	c.runner.detailTypes = detailTypes
	return c
}

type wp8bSessionOrder struct {
	sym     string
	side    ledger.Side
	rcept   string
	session timeline.Date
	qty     int64
}

func (o wp8bSessionOrder) String() string {
	return fmt.Sprintf("%s/%v/%s/%s/qty=%d", o.sym, o.side, o.rcept, o.session.ISO(), o.qty)
}

func wp8bSortOrders(in []wp8bSessionOrder) []string {
	out := make([]string, len(in))
	for i, o := range in {
		out[i] = o.String()
	}
	sort.Strings(out)
	return out
}

func wp8bRceptFromCID(cid string) string {
	parts := strings.Split(cid, ":")
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

func wp8bLiveEntryOrders(t *testing.T, wal *execution.WAL) []wp8bSessionOrder {
	t.Helper()
	seen := map[string]bool{}
	var out []wp8bSessionOrder
	for _, rec := range wal.Records() {
		if rec.Kind != "PRE_SUBMIT" || rec.Side != ledger.SideBuy || seen[rec.ClientOrderID] {
			continue
		}
		seen[rec.ClientOrderID] = true
		out = append(out, wp8bSessionOrder{
			sym:     rec.Symbol,
			side:    rec.Side,
			rcept:   wp8bRceptFromCID(rec.ClientOrderID),
			session: timeline.DateFromKSTMicros(rec.TimestampUs),
			qty:     rec.OrderQtyTicks / 100_000_000,
		})
	}
	return out
}

type wp8bCourtOrder struct {
	decision timeline.DecisionTime
	date     timeline.Date
	req      execution.OrderRequest
}

type wp8bCourtRecorder struct {
	inner  engine.Strategy
	orders []wp8bCourtOrder
}

func (c *wp8bCourtRecorder) Name() string { return c.inner.Name() }

func (c *wp8bCourtRecorder) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	orders, err := c.inner.OnDecision(ctx)
	for _, o := range orders {
		c.orders = append(c.orders, wp8bCourtOrder{decision: ctx.DecisionTime(), date: ctx.Date(), req: o})
	}
	return orders, err
}

func wp8bCourtDisclosureFact(t *testing.T, seq uint64, item opendart.ListItem, zipBytes []byte, parser event.Parser, supersedes string) timeline.Fact {
	t.Helper()
	filed, err := timeline.ParseDate(item.RceptDt)
	if err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(t.TempDir(), item.RceptNo+".zip")
	if err := os.WriteFile(zipPath, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := opendart.ReadZipPlainText(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.Parse(event.DisclosureInput{
		RceptNo: item.RceptNo, RceptDt: filed.ISO(), StockCode: item.StockCode,
		CorpName: item.CorpName, ReportName: item.ReportNm, PlainText: text,
	})
	if err != nil {
		t.Fatalf("court parse %s: %v", item.RceptNo, err)
	}
	availUs := filed.KSTMarketOpenMicros() + 9*3600*1_000_000
	ts := timeline.Timestamps{Event: timeline.NewEventTs(availUs), Available: timeline.NewAvailableTs(availUs)}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: item.StockCode, Kind: timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{
			RceptNo:     item.RceptNo,
			Supersedes:  supersedes,
			StockCode:   item.StockCode,
			ReportName:  item.ReportNm,
			EventTs:     ts.Event,
			AvailableTs: ts.Available,
			Payload:     parsed.StreamPayload(),
		},
	}
}

func (v *wp8bVenue) zipBytes(rc string) []byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]byte(nil), v.zips[rc]...)
}
