package streamjsonl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const tenderPlain = "현금 공개매수가격 13,000원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 2024-05-02 ~ 2024-05-20"

func disclosureLine(t testing.TB, date timeline.Date, symbol string, fam event.Family, rceptNo, supersedes, reportName, plain string) string {
	t.Helper()
	ts := date.KSTMarketOpenMicros() + EOD1800OffsetMicros
	b, err := json.Marshal(Record{
		Kind: "disclosure", Date: date,
		EventTs: timeline.NewEventTs(ts), AvailableTs: timeline.NewAvailableTs(ts), ReceivedTs: timeline.NewReceivedTs(ts),
		Symbol: symbol, Market: "KRX_KOSPI",
		Disclosure: &Disclosure{
			Family: fam, RceptNo: rceptNo, Supersedes: supersedes,
			ReportName: reportName, PlainText: plain, TimeSource: "estimated_eod_1800_kst",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type hookedParser struct {
	inner   event.Parser
	onParse func(rceptNo string)
}

func (p hookedParser) Family() event.Family { return p.inner.Family() }

func (p hookedParser) Matches(reportName string) bool { return p.inner.Matches(reportName) }

func (p hookedParser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	p.onParse(in.RceptNo)
	return p.inner.Parse(in)
}

func hookTenderParser(t *testing.T, onParse func(rceptNo string)) {
	t.Helper()
	orig := disclosureParsers
	hooked := make([]event.Parser, len(orig))
	copy(hooked, orig)
	for i, p := range hooked {
		if p.Family() == event.FamilyTender {
			hooked[i] = hookedParser{inner: p, onParse: onParse}
		}
	}
	disclosureParsers = hooked
	t.Cleanup(func() { disclosureParsers = orig })
}

func barLine(date timeline.Date, symbol string, open, high, low, closePx int64) string {
	ts := date.KSTMarketCloseMicros()
	return fmt.Sprintf(`{"kind":"bar","date":"%s","event_ts":%d,"available_ts":%d,"received_ts":%d,"symbol":"%s","market":"KRX_KOSPI","bar":{"raw_open":"%d","raw_high":"%d","raw_low":"%d","raw_close":"%d","prev_close":"%d","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		date.ISO(), ts, ts, ts, symbol, open, high, low, closePx, closePx)
}

func joinLines(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

func TestDecodeStreamReportsEarliestFailingLine(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	d3 := timeline.MakeDate(2024, time.May, 7)
	validBar := barLine(d1, "005930", 10_000, 10_100, 9_900, 10_000)
	semanticBad := barLine(d2, "005930", 10_000, 9_500, 10_000, 10_000)
	semanticFixed := barLine(d2, "005930", 10_000, 10_000, 10_000, 10_000)
	parseBad := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000001", "", "공개매수신고서", "깨진 본문 아무 필드도 없음")
	parseFixed := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000001", "", "공개매수신고서", tenderPlain)
	laterBar := barLine(d3, "005930", 10_000, 10_000, 10_000, 10_000)
	jsonBad := `{"kind":"bar","date":`
	crossParent := disclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", tenderPlain)
	crossChild := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", tenderPlain)

	cases := []struct {
		name string
		body string
		want string
	}{
		{"semantic_before_parse_and_json", joinLines(validBar, semanticBad, parseBad, laterBar, jsonBad), "line 2: invalid non-halted OHLC bounds"},
		{"parse_before_json", joinLines(validBar, semanticFixed, parseBad, laterBar, jsonBad), "line 3: malformed tender offer disclosure 20240503000001"},
		{"json_last", joinLines(validBar, semanticFixed, parseFixed, laterBar, jsonBad), "line 5: "},
		{"stateful_before_parse", joinLines(crossParent, crossChild, parseBad, jsonBad), "line 2: disclosure 20240503000002 (000660) cannot supersede cross-symbol 20240502000001 (005930)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 20; i++ {
				_, _, err := Decode(strings.NewReader(tc.body))
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("iteration %d: got %v, want prefix %q", i, err, tc.want)
				}
			}
		})
	}
	readFailure := errors.New("synthetic read failure")
	readCases := []struct {
		name string
		body string
		want string
	}{
		{"read_failure_after_bad_line", joinLines(validBar, semanticBad), "line 2: invalid non-halted OHLC bounds"},
		{"read_failure_after_valid_lines", joinLines(validBar, semanticFixed), "line 3: synthetic read failure"},
	}
	for _, tc := range readCases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 20; i++ {
				_, _, err := Decode(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(readFailure)))
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("iteration %d: got %v, want prefix %q", i, err, tc.want)
				}
			}
		})
	}
}

func TestDecodeStreamAcrossDecodeWindows(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	parent := disclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", tenderPlain)
	windowFiller := "{" + strings.Repeat(" ", decodeWindowBytes) + parent[1:]
	bar := barLine(d2, "005930", 10_000, 10_000, 10_000, 10_000)
	sameSymbolChild := disclosureLine(t, d2, "005930", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", tenderPlain)
	crossSymbolChild := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", tenderPlain)

	body := joinLines(windowFiller, bar, "", sameSymbolChild)
	stream, gotHash, err := Decode(strings.NewReader(body))
	if err != nil {
		t.Fatalf("decode across windows: %v", err)
	}
	sum := sha256.Sum256([]byte(body))
	if gotHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("data sha %s does not cover every window", gotHash)
	}
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("empty stream")
	}
	facts := stream.CausalSlice(timeline.NewDecisionTime(last.Micros()))
	if len(facts) != 3 {
		t.Fatalf("expected 3 facts, got %d", len(facts))
	}
	seqs := make(map[uint64]bool, len(facts))
	for _, cf := range facts {
		seqs[cf.Value().Seq] = true
	}
	for seq := uint64(1); seq <= 3; seq++ {
		if !seqs[seq] {
			t.Fatalf("missing seq %d across windows: %v", seq, seqs)
		}
	}

	cases := []struct {
		name string
		body string
		want string
	}{
		{"commit_error_after_window", joinLines(windowFiller, bar, "", crossSymbolChild), "line 4: disclosure 20240503000002 (000660) cannot supersede cross-symbol 20240502000001 (005930)"},
		{"json_error_after_window", joinLines(windowFiller, bar, "{"), "line 3: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := Decode(strings.NewReader(tc.body))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want prefix %q", err, tc.want)
			}
		})
	}
}

func TestDecodeStreamKeepsWindowLinesIntactPastReaderBuffer(t *testing.T) {
	t.Parallel()
	d := timeline.MakeDate(2024, time.May, 2)
	const n = 400
	lines := make([]string, n)
	want := make(map[string]bool, n)
	for i := range lines {
		sym := fmt.Sprintf("%06d", 100000+i)
		lines[i] = barLine(d, sym, 10_000+int64(i), 10_100+int64(i), 9_900+int64(i), 10_000+int64(i))
		want[sym] = true
	}
	body := joinLines(lines...)
	if len(body) <= 64*1024 || len(body) >= decodeWindowBytes {
		t.Fatalf("body size %d must exceed the reader buffer and fit one decode window", len(body))
	}
	stream, _, err := Decode(strings.NewReader(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("empty stream")
	}
	facts := stream.CausalSlice(timeline.NewDecisionTime(last.Micros()))
	if len(facts) != n {
		t.Fatalf("expected %d facts, got %d", n, len(facts))
	}
	for _, cf := range facts {
		f := cf.Value()
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok {
			t.Fatalf("unexpected payload %T", f.Payload)
		}
		i := int64(f.Seq) - 1
		wantOpen, err := fixed.PriceFromInt(10_000 + i)
		if err != nil {
			t.Fatal(err)
		}
		if wantSym := fmt.Sprintf("%06d", 100000+i); bar.Symbol != wantSym || bar.RawOpen.Ticks() != wantOpen.Ticks() {
			t.Fatalf("seq %d decoded %s open %d, want %s open %d", f.Seq, bar.Symbol, bar.RawOpen.Ticks(), wantSym, wantOpen.Ticks())
		}
		delete(want, bar.Symbol)
	}
	if len(want) != 0 {
		t.Fatalf("%d symbols missing after decode", len(want))
	}
}

func TestDecodeStreamIsolatesParserPanics(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	var mu sync.Mutex
	parsed := make(map[string]int)
	hookTenderParser(t, func(rceptNo string) {
		mu.Lock()
		parsed[rceptNo]++
		mu.Unlock()
		if strings.HasSuffix(rceptNo, "999") {
			panic("synthetic parser panic " + rceptNo)
		}
	})
	validBar := barLine(d1, "005930", 10_000, 10_100, 9_900, 10_000)
	badBar := barLine(d2, "005930", 10_000, 9_500, 10_000, 10_000)
	panicking := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000999", "", "공개매수신고서", tenderPlain)
	parent := disclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", tenderPlain)
	crossChild := disclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", tenderPlain)
	badSymbol := disclosureLine(t, d2, "ABC", event.FamilyTender, "20240503000999", "", "공개매수신고서", tenderPlain)

	var many []string
	for i := 0; i < 16; i++ {
		many = append(many, disclosureLine(t, d2, fmt.Sprintf("%06d", 100000+i), event.FamilyTender, fmt.Sprintf("20240503%06d", 100+i), "", "공개매수신고서", tenderPlain))
	}

	cases := []struct {
		name       string
		body       string
		want       string
		wantPanic  bool
		wantParsed int
	}{
		{"panic_is_earliest_failure", joinLines(validBar, panicking), "line 2: disclosure 20240503000999: ", true, 1},
		{"panic_after_stateful_failure", joinLines(parent, crossChild, panicking), "line 2: disclosure 20240503000002 (000660) cannot supersede cross-symbol", false, -1},
		{"panic_after_semantic_failure", joinLines(validBar, badBar, panicking), "line 2: invalid non-halted OHLC bounds", false, 0},
		{"gate_rejects_before_parse", joinLines(validBar, badSymbol), "line 2: ", false, 0},
		{"no_parse_after_semantic_failure", joinLines(append([]string{validBar, badBar}, many...)...), "line 2: invalid non-halted OHLC bounds", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			clear(parsed)
			mu.Unlock()
			_, _, err := Decode(strings.NewReader(tc.body))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want prefix %q", err, tc.want)
			}
			if got := strings.Contains(err.Error(), "panic"); got != tc.wantPanic {
				t.Fatalf("panic reported=%v, want %v: %v", got, tc.wantPanic, err)
			}
			if tc.wantParsed >= 0 {
				mu.Lock()
				n := 0
				for _, c := range parsed {
					n += c
				}
				mu.Unlock()
				if n != tc.wantParsed {
					t.Fatalf("parser invoked %d times, want %d", n, tc.wantParsed)
				}
			}
		})
	}
}

func TestDecodeStreamParsesIndependentDisclosuresConcurrently(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
	var arrivals atomic.Int32
	second := make(chan struct{})
	var overlapped atomic.Bool
	hookTenderParser(t, func(string) {
		switch arrivals.Add(1) {
		case 1:
			select {
			case <-second:
				overlapped.Store(true)
			case <-time.After(10 * time.Second):
			}
		case 2:
			close(second)
		}
	})
	d := timeline.MakeDate(2024, time.May, 3)
	body := joinLines(
		disclosureLine(t, d, "005930", event.FamilyTender, "20240503000001", "", "공개매수신고서", tenderPlain),
		disclosureLine(t, d, "000660", event.FamilyTender, "20240503000002", "", "공개매수신고서", tenderPlain),
	)
	if _, _, err := Decode(strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if !overlapped.Load() {
		t.Fatal("expected independent disclosures to be parsed concurrently")
	}
}

type repeatedByte byte

func (b repeatedByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func TestDecodeRefusesALineOverTheLimit(t *testing.T) {
	t.Parallel()
	_, _, err := Decode(io.LimitReader(repeatedByte('X'), maxLineBytes+64*1024))
	if err == nil || !strings.Contains(err.Error(), "line 1: stream line exceeds 167772160 bytes") {
		t.Fatalf("a line over 160 MiB must be refused, got %v", err)
	}
}

func TestOnlyReaderFailuresAreReadErrors(t *testing.T) {
	t.Parallel()
	failure := errors.New("disk gone")
	var readErr ReadError
	if _, _, err := Decode(iotest.ErrReader(failure)); !errors.As(err, &readErr) || !errors.Is(err, failure) {
		t.Errorf("a failing reader gave %v, want a ReadError that wraps its cause", err)
	}
	if _, _, err := Decode(strings.NewReader("{")); err == nil || errors.As(err, &readErr) {
		t.Errorf("an invalid line gave %v, want an error that is not a ReadError", err)
	}
}
