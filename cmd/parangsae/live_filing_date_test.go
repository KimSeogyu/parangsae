package main

import (
	"context"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLiveParsesAnAfterHoursFilingOnItsSubmissionDateLikeCourt(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	submitted := timeline.MakeDate(2024, time.December, 13)
	published := timeline.MakeDate(2024, time.December, 16)
	end := instrument.AddKRXTradingDays(published, 10)
	item := v.addFiling(t, wp8bFiling{sym: "005930", corpCode: "00126380", corpName: "삼성전자", filed: submitted, seq: 657, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, published, end, "")})
	item.RceptDt = published.Compact()
	c := newWP8bClockedRunner(t, v, f)
	pf, ok := c.runner.parseActiveFiling(c.runner.newPollCycle(context.Background(), wp8bKST(published, 18, 30, 0)), item)
	if !ok {
		t.Fatal("live could not parse the after-hours filing")
	}
	if pf.parsed.EventDate != submitted {
		t.Fatalf("live parsed rcept_no %s on %s; court parses it on its rcept_no submission date %s", item.RceptNo, pf.parsed.EventDate.ISO(), submitted.ISO())
	}
}
