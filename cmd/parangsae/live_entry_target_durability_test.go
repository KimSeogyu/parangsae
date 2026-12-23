package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const entryOrderPath = "/uapi/domestic-stock/v1/trading/order-cash"

type liveDiskImage struct {
	wal    []byte
	ledger []byte
}

func readLiveDiskImage(f wp8bLiveFiles) (liveDiskImage, error) {
	wal, err := os.ReadFile(f.wal)
	if err != nil {
		return liveDiskImage{}, err
	}
	led, err := os.ReadFile(f.ledger)
	return liveDiskImage{wal: wal, ledger: led}, err
}

func (img liveDiskImage) restore(t *testing.T, f wp8bLiveFiles) {
	t.Helper()
	if err := os.WriteFile(f.wal, img.wal, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.ledger, img.ledger, 0o600); err != nil {
		t.Fatal(err)
	}
}

func interceptFirstOrder(t *testing.T, v *wp8bVenue, onFirst http.HandlerFunc) {
	t.Helper()
	var once sync.Once
	next := http.HandlerFunc(v.serve)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled := false
		if r.URL.Path == entryOrderPath {
			once.Do(func() {
				onFirst(w, r)
				handled = true
			})
		}
		if !handled {
			next(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	v.srv = srv
}

type entryCrashCase struct {
	strategy string
	sym      string
	entryDay timeline.Date
	exitDay  timeline.Date
	filing   func(t *testing.T, v *wp8bVenue) opendart.ListItem
	runner   func(t *testing.T, v *wp8bVenue, f wp8bLiveFiles) *wp8bClockedRunner
}

func entryCrashCases() []entryCrashCase {
	const rightsSym = "247540"
	filed := instrument.AddKRXTradingDays(w2OfferDay, -10)
	return []entryCrashCase{
		{
			strategy: "tender", sym: w2TenderSym, entryDay: w2OfferDay, exitDay: w2SessionsAfterOffer(9),
			filing: func(t *testing.T, v *wp8bVenue) opendart.ListItem {
				return w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
			},
			runner: newWP8bClockedRunner,
		},
		{
			strategy: "rights", sym: rightsSym, entryDay: w2OfferDay, exitDay: w2SessionsAfterOffer(5),
			filing: func(t *testing.T, v *wp8bVenue) opendart.ListItem {
				return v.addFiling(t, wp8bFiling{sym: rightsSym, corpCode: "01133217", corpName: "에코프로비엠", filed: filed, seq: 10, reportNm: "주요사항보고서(유상증자결정)", xml: wp8bRightsXML(w2OfferDay)})
			},
			runner: func(t *testing.T, v *wp8bVenue, f wp8bLiveFiles) *wp8bClockedRunner {
				return newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
			},
		},
	}
}

func crashDuringEntry(t *testing.T, tc entryCrashCase, v *wp8bVenue, f wp8bLiveFiles) (atPost, afterReport liveDiskImage) {
	t.Helper()
	var postErr error
	interceptFirstOrder(t, v, func(w http.ResponseWriter, r *http.Request) {
		atPost, postErr = readLiveDiskImage(f)
		v.serve(w, r)
	})
	c := tc.runner(t, v, f)
	if err := c.poll(wp8bKST(tc.entryDay, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("setup: expected one entry order, got %d", got)
	}
	afterPoll, err := readLiveDiskImage(f)
	if postErr != nil || err != nil {
		t.Fatalf("copy the live files: at the post %v, after the poll %v", postErr, err)
	}
	return atPost, liveDiskImage{wal: afterPoll.wal, ledger: atPost.ledger}
}

func fillCrashedEntry(t *testing.T, tc entryCrashCase, v *wp8bVenue, cashWon int64) {
	t.Helper()
	const spotWon = 60_000
	qty := w2OrdQty(t, v.buyPosts()[0])
	v.mu.Lock()
	v.ccldRows[0]["ord_dt"], v.ccldRows[0]["ord_tmd"] = tc.entryDay.Compact(), "100000"
	v.mu.Unlock()
	v.fillOrder("0000001", qty, qty*spotWon, spotWon)
	v.setAccount(cashWon-qty*spotWon-w2FeeFloorWon(qty*spotWon), map[string]int64{tc.sym: qty})
}

func TestLiveEntryInterruptedBeforeItsSnapshotStillSellsOnThePlannedDay(t *testing.T) {
	const cashWon = 50_000_000
	for _, tc := range entryCrashCases() {
		for _, crash := range []string{"while_the_order_is_posted", "after_the_report_is_logged"} {
			t.Run(tc.strategy+"/"+crash, func(t *testing.T) {
				wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
				v, f := wp8bSetupLive(t, cashWon)
				v.setDartByRange([]opendart.ListItem{tc.filing(t, v)})
				image, afterReport := crashDuringEntry(t, tc, v, f)
				if crash == "after_the_report_is_logged" {
					image = afterReport
				}
				image.restore(t, f)
				fillCrashedEntry(t, tc, v, cashWon)

				args := wp8bWithStrategy(f.args(v), tc.strategy)
				if rc, out := wp8bRunAt(t, wp8bKST(tc.entryDay, 10, 5, 0), append(args, "--reset-halt")); rc != 0 {
					t.Fatalf("restart rc=%d\n%s", rc, out)
				}
				for d := instrument.AddKRXTradingDays(tc.entryDay, 1); !d.After(tc.exitDay); d = instrument.AddKRXTradingDays(d, 1) {
					if got := len(w2SellPosts(v)); got != 0 {
						t.Fatalf("sold before %s, planned exit %s", d.ISO(), tc.exitDay.ISO())
					}
					if rc, out := wp8bRunAt(t, wp8bKST(d, 10, 0, 0), args); rc != 0 {
						t.Fatalf("%s restart rc=%d\n%s", d.ISO(), rc, out)
					}
				}
				if buys, sells := len(v.buyPosts()), len(w2SellPosts(v)); buys != 1 || sells != 1 {
					t.Fatalf("by the planned exit %s: buys=%d sells=%d, want one of each", tc.exitDay.ISO(), buys, sells)
				}
			})
		}
	}
}

func TestLiveEntryIsHeldUntilItsExitTargetIsOnDisk(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	tc := entryCrashCases()[0]
	v, f := wp8bSetupLive(t, 50_000_000)
	v.setDartByRange([]opendart.ListItem{tc.filing(t, v)})
	c := tc.runner(t, v, f)
	blocker := filepath.Join(f.dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.runner.ledgerStatePath = filepath.Join(blocker, "ledger.json")
	if err := c.poll(wp8bKST(tc.entryDay, 10, 0, 0)); err == nil {
		t.Fatal("a poll that cannot save the exit target must fail")
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("%d order(s) left without a saved exit target", got)
	}
	if exit, scheduled := c.runner.state.targetExit[tc.sym]; scheduled {
		t.Fatalf("a held order must not leave an exit scheduled for %s", exit.ISO())
	}
	c.runner.ledgerStatePath = f.ledger
	if err := c.poll(wp8bKST(tc.entryDay, 10, 1, 0)); err != nil {
		t.Fatalf("poll after the disk recovered: %v", err)
	}
	_, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(v.buyPosts()); got != 1 || st.targetExit[tc.sym] != tc.exitDay {
		t.Fatalf("after the disk recovered: buys=%d exit=%s, want one buy and exit %s", got, st.targetExit[tc.sym].ISO(), tc.exitDay.ISO())
	}
}

func TestLiveRejectedEntryLeavesTheSymbolOpenToARivalOfferInTheSamePoll(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offers := w2AddRivalOffers(t, v, w2SessionsAfterOffer(2))
	v.setDartByRange([]opendart.ListItem{offers.held, offers.rival})
	interceptFirstOrder(t, v, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"APBK0919","msg1":"synthetic definitive order reject"}`))
	})
	c := newWP8bClockedRunner(t, v, f)
	_ = c.poll(wp8bKST(w2OfferDay, 10, 0, 0))
	w2AssertEntries(t, c, offers.held, offers.rival)
	_, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.pendingRcept[w2TenderSym]; got != offers.rival.RceptNo || len(v.buyPosts()) != 1 {
		t.Fatalf("saved entry=%q accepted buys=%d, want the rival offer %s bought once", got, len(v.buyPosts()), offers.rival.RceptNo)
	}
}
