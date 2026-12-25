package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBuybackCliffExitsEarlyOnlyWhenTreasurySharesReachAnOutsider(t *testing.T) {
	t.Parallel()
	const holdDays = 8
	acquireText := "1. 취득예정주식(주) | 보통주식 | 10,000\n2. 취득예정금액(원) | 보통주식 | 150,000,000\n"
	disposal := func(purpose, counterparty string) string {
		text := "1. 처분예정주식(주) | 보통주식 | 12,000\n기타주식 | -\n3. 처분예정금액(원) | 보통주식 | 180,000,000\n기타주식 | -\n5. 처분목적 | " + purpose +
			"\n6. 처분방법 | 시장을 통한 매도(주) | -\n시간외대량매매(주) | -\n장외처분(주) | 12,000\n기 타(주) | -\n"
		if counterparty != "" {
			text += "【처분 대상자별 회사 및 최대주주와의 관계, 선정경위 등】\n처분대상자 | 회사 또는 최대주주와의 관계 | 선정경위 | 처분주식수(주) | 비고\n" + counterparty + "\n"
		}
		return text
	}
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 16)
	parseBB := func(d timeline.Date, rcept, reportNm, plain string) buyback.Doc {
		p, err := buyback.Parser{}.Parse(event.DisclosureInput{
			RceptNo: rcept, RceptDt: d.Compact(), StockCode: "005930", ReportName: reportNm, PlainText: plain,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p.Detail.(buyback.Doc)
	}
	soldOn := func(plain string) timeline.Date {
		t.Helper()
		var w wp9Facts
		w.flatBars(dates, "005930", spec.MarketEquity, 15_000)
		w.disclosure(int64(dates[0].KSTMarketCloseMicros()), "005930", "20240304000001", "",
			parseBB(dates[0], "20240304000001", "주요사항보고서(자기주식취득결정)", acquireText))
		w.disclosure(int64(dates[3].KSTMarketCloseMicros()), "005930", "20240307000001", "",
			parseBB(dates[3], "20240307000001", "주요사항보고서(자기주식처분결정)", plain))
		_, tel := wp9Run(t, &w, newBuybackCliffStrat(holdDays))
		sells := wp9FillDates(tel, "005930", spec.SideSell)
		if len(sells) != 1 {
			t.Fatalf("sells = %v, want one exit", wp9ISO(sells))
		}
		return sells[0]
	}
	scheduled := soldOn(disposal("임직원 상여 지급", ""))
	for _, purpose := range []string{"주식기준보상 지급", "장기인센티브(LTI) 지급", "사내복지기금 출연"} {
		if got := soldOn(disposal(purpose, "")); got != scheduled {
			t.Fatalf("%s: sold on %s, want the scheduled exit %s", purpose, got.ISO(), scheduled.ISO())
		}
	}
	early := soldOn(disposal("재무구조 개선", "(주)이루온 | 없음 | 전략적 제휴 | 12,000 | -"))
	if !early.Before(scheduled) {
		t.Fatalf("a sale to an outside company sold on %s, want before the scheduled exit %s", early.ISO(), scheduled.ISO())
	}
}
