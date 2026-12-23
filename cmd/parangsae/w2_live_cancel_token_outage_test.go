package main

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2LiveWithdrawalCancelGoesOutOnceTheTokenOutageEnds(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	day := timeline.MakeDate(2026, time.December, 14)
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	var tokenDown atomic.Bool
	v.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/oauth2/tokenP":
			v.serve(w, r)
		case tokenDown.Load():
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "w2-token", "expires_in": 301})
		}
	})
	filing := func(seq int, reportNm, xml string) opendart.ListItem {
		item := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: day, seq: seq, reportNm: reportNm, xml: xml})
		item.FlrNm = "갑홀딩스"
		return item
	}
	cancelPosts := func() int {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.cancelPost
	}
	offer := filing(21, "공개매수신고서", wp8bOfferXML(66_000, day, instrument.AddKRXTradingDays(day, 12), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(day, 10, 0, 0)); err != nil || len(v.buyPosts()) != 1 {
		t.Fatalf("entry poll: buys=%d err=%v", len(v.buyPosts()), err)
	}
	cid := c.wal.Records()[0].ClientOrderID
	withdrawal := filing(22, "공개매수철회신고서", "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 "+offer.RceptNo+"</P></DOCUMENT>")
	v.setDartByRange([]opendart.ListItem{offer, withdrawal})
	time.Sleep(1100 * time.Millisecond)

	tokenDown.Store(true)
	if err := c.poll(wp8bKST(day, 10, 1, 0)); err == nil {
		t.Fatal("a cancel that could not be sent must fail the poll")
	}
	if e, _ := c.guard.Order(cid); e.State != execution.StatePendingCancel || c.guard.IsHalted() || cancelPosts() != 0 {
		t.Fatalf("outage: state=%s halted=%v cancel posts=%d, want PendingCancel without a halt", e.State, c.guard.IsHalted(), cancelPosts())
	}

	tokenDown.Store(false)
	for minute := 2; minute < 4; minute++ {
		if err := c.poll(wp8bKST(day, 10, minute, 0)); err != nil {
			t.Fatalf("poll 10:%02d after the outage: %v", minute, err)
		}
	}
	if e, _ := c.guard.Order(cid); e.State != execution.StateCanceled || c.guard.IsHalted() || cancelPosts() != 1 {
		t.Fatalf("recovery: state=%s halted=%v cancel posts=%d, want one cancel and Canceled", e.State, c.guard.IsHalted(), cancelPosts())
	}
}
