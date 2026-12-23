package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

type wp4HookedParser struct {
	inner   event.Parser
	onParse func(rceptNo string)
}

func (p wp4HookedParser) Family() event.Family { return p.inner.Family() }

func (p wp4HookedParser) Matches(reportName string) bool { return p.inner.Matches(reportName) }

func (p wp4HookedParser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	p.onParse(in.RceptNo)
	return p.inner.Parse(in)
}

func wp4HookTenderParser(t *testing.T, onParse func(rceptNo string)) {
	t.Helper()
	orig := streamDisclosureParsers
	hooked := make([]event.Parser, len(orig))
	copy(hooked, orig)
	for i, p := range hooked {
		if p.Family() == event.FamilyTender {
			hooked[i] = wp4HookedParser{inner: p, onParse: onParse}
		}
	}
	streamDisclosureParsers = hooked
	t.Cleanup(func() { streamDisclosureParsers = orig })
}

func wp4BarLine(date timeline.Date, symbol string, open, high, low, closePx int64) string {
	ts := date.KSTMarketCloseMicros()
	return fmt.Sprintf(`{"kind":"bar","date":"%s","event_ts":%d,"available_ts":%d,"received_ts":%d,"symbol":"%s","market":"KRX_KOSPI","bar":{"raw_open":"%d","raw_high":"%d","raw_low":"%d","raw_close":"%d","prev_close":"%d","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		date.ISO(), ts, ts, ts, symbol, open, high, low, closePx, closePx)
}

func wp4JoinLines(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

func TestWP4DecodeStreamReportsEarliestFailingLine(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	d3 := timeline.MakeDate(2024, time.May, 7)
	validBar := wp4BarLine(d1, "005930", 10_000, 10_100, 9_900, 10_000)
	semanticBad := wp4BarLine(d2, "005930", 10_000, 9_500, 10_000, 10_000)
	semanticFixed := wp4BarLine(d2, "005930", 10_000, 10_000, 10_000, 10_000)
	parseBad := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000001", "", "공개매수신고서", "깨진 본문 아무 필드도 없음")
	parseFixed := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000001", "", "공개매수신고서", wp4TenderPlain)
	laterBar := wp4BarLine(d3, "005930", 10_000, 10_000, 10_000, 10_000)
	jsonBad := `{"kind":"bar","date":`
	crossParent := wp4DisclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", wp4TenderPlain)
	crossChild := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain)

	cases := []struct {
		name string
		body string
		want string
	}{
		{"semantic_before_parse_and_json", wp4JoinLines(validBar, semanticBad, parseBad, laterBar, jsonBad), "line 2: invalid non-halted OHLC bounds"},
		{"parse_before_json", wp4JoinLines(validBar, semanticFixed, parseBad, laterBar, jsonBad), "line 3: malformed tender offer disclosure 20240503000001"},
		{"json_last", wp4JoinLines(validBar, semanticFixed, parseFixed, laterBar, jsonBad), "line 5: "},
		{"stateful_before_parse", wp4JoinLines(crossParent, crossChild, parseBad, jsonBad), "line 2: disclosure 20240503000002 (000660) cannot supersede cross-symbol 20240502000001 (005930)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 20; i++ {
				_, _, err := DecodeStreamJSONL(strings.NewReader(tc.body))
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("iteration %d: got %v, want prefix %q", i, err, tc.want)
				}
			}
		})
	}
	readFailure := errors.New("wp4 synthetic read failure")
	readCases := []struct {
		name string
		body string
		want string
	}{
		{"read_failure_after_bad_line", wp4JoinLines(validBar, semanticBad), "line 2: invalid non-halted OHLC bounds"},
		{"read_failure_after_valid_lines", wp4JoinLines(validBar, semanticFixed), "line 3: wp4 synthetic read failure"},
	}
	for _, tc := range readCases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 20; i++ {
				_, _, err := DecodeStreamJSONL(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(readFailure)))
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("iteration %d: got %v, want prefix %q", i, err, tc.want)
				}
			}
		})
	}
}

func TestWP4DecodeStreamAcrossDecodeWindows(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	parent := wp4DisclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", wp4TenderPlain)
	windowFiller := "{" + strings.Repeat(" ", streamDecodeWindowBytes) + parent[1:]
	bar := wp4BarLine(d2, "005930", 10_000, 10_000, 10_000, 10_000)
	sameSymbolChild := wp4DisclosureLine(t, d2, "005930", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain)
	crossSymbolChild := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain)

	body := wp4JoinLines(windowFiller, bar, "", sameSymbolChild)
	stream, gotHash, err := DecodeStreamJSONL(strings.NewReader(body))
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
		{"commit_error_after_window", wp4JoinLines(windowFiller, bar, "", crossSymbolChild), "line 4: disclosure 20240503000002 (000660) cannot supersede cross-symbol 20240502000001 (005930)"},
		{"json_error_after_window", wp4JoinLines(windowFiller, bar, "{"), "line 3: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := DecodeStreamJSONL(strings.NewReader(tc.body))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want prefix %q", err, tc.want)
			}
		})
	}
}

func TestWP4DecodeStreamKeepsWindowLinesIntactPastReaderBuffer(t *testing.T) {
	t.Parallel()
	d := timeline.MakeDate(2024, time.May, 2)
	const n = 400
	lines := make([]string, n)
	want := make(map[string]bool, n)
	for i := range lines {
		sym := fmt.Sprintf("%06d", 100000+i)
		lines[i] = wp4BarLine(d, sym, 10_000+int64(i), 10_100+int64(i), 9_900+int64(i), 10_000+int64(i))
		want[sym] = true
	}
	body := wp4JoinLines(lines...)
	if len(body) <= 64*1024 || len(body) >= streamDecodeWindowBytes {
		t.Fatalf("body size %d must exceed the reader buffer and fit one decode window", len(body))
	}
	stream, _, err := DecodeStreamJSONL(strings.NewReader(body))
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

func TestWP4DecodeStreamIsolatesParserPanics(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	var mu sync.Mutex
	parsed := make(map[string]int)
	wp4HookTenderParser(t, func(rceptNo string) {
		mu.Lock()
		parsed[rceptNo]++
		mu.Unlock()
		if strings.HasSuffix(rceptNo, "999") {
			panic("wp4 synthetic parser panic " + rceptNo)
		}
	})
	validBar := wp4BarLine(d1, "005930", 10_000, 10_100, 9_900, 10_000)
	badBar := wp4BarLine(d2, "005930", 10_000, 9_500, 10_000, 10_000)
	panicking := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000999", "", "공개매수신고서", wp4TenderPlain)
	parent := wp4DisclosureLine(t, d1, "005930", event.FamilyTender, "20240502000001", "", "공개매수신고서", wp4TenderPlain)
	crossChild := wp4DisclosureLine(t, d2, "000660", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain)
	badSymbol := wp4DisclosureLine(t, d2, "ABC", event.FamilyTender, "20240503000999", "", "공개매수신고서", wp4TenderPlain)

	var many []string
	for i := 0; i < 16; i++ {
		many = append(many, wp4DisclosureLine(t, d2, fmt.Sprintf("%06d", 100000+i), event.FamilyTender, fmt.Sprintf("20240503%06d", 100+i), "", "공개매수신고서", wp4TenderPlain))
	}

	cases := []struct {
		name       string
		body       string
		want       string
		wantPanic  bool
		wantParsed int
	}{
		{"panic_is_earliest_failure", wp4JoinLines(validBar, panicking), "line 2: disclosure 20240503000999: ", true, 1},
		{"panic_after_stateful_failure", wp4JoinLines(parent, crossChild, panicking), "line 2: disclosure 20240503000002 (000660) cannot supersede cross-symbol", false, -1},
		{"panic_after_semantic_failure", wp4JoinLines(validBar, badBar, panicking), "line 2: invalid non-halted OHLC bounds", false, 0},
		{"gate_rejects_before_parse", wp4JoinLines(validBar, badSymbol), "line 2: ", false, 0},
		{"no_parse_after_semantic_failure", wp4JoinLines(append([]string{validBar, badBar}, many...)...), "line 2: invalid non-halted OHLC bounds", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			clear(parsed)
			mu.Unlock()
			_, _, err := DecodeStreamJSONL(strings.NewReader(tc.body))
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

func TestWP4DecodeStreamParsesIndependentDisclosuresConcurrently(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
	var arrivals atomic.Int32
	second := make(chan struct{})
	var overlapped atomic.Bool
	wp4HookTenderParser(t, func(string) {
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
	body := wp4JoinLines(
		wp4DisclosureLine(t, d, "005930", event.FamilyTender, "20240503000001", "", "공개매수신고서", wp4TenderPlain),
		wp4DisclosureLine(t, d, "000660", event.FamilyTender, "20240503000002", "", "공개매수신고서", wp4TenderPlain),
	)
	if _, _, err := DecodeStreamJSONL(strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if !overlapped.Load() {
		t.Fatal("expected independent disclosures to be parsed concurrently")
	}
}

func TestWP4StreamDecodeAndReceiptIndependentOfGOMAXPROCS(t *testing.T) {
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "dev.jsonl")
	if err := WriteStreamJSONL(streamPath, buildCLITenderRecords(2024, 6)); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		hash    string
		facts   []timeline.Fact
		receipt []byte
	}
	judgeAt := func(procs int) outcome {
		prev := runtime.GOMAXPROCS(procs)
		defer runtime.GOMAXPROCS(prev)
		stream, hash, err := LoadStreamJSONL(streamPath)
		if err != nil {
			t.Fatal(err)
		}
		last, ok := stream.LastAvailable()
		if !ok {
			t.Fatal("empty stream")
		}
		var facts []timeline.Fact
		for _, cf := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
			facts = append(facts, cf.Value())
		}
		runDir := filepath.Join(dir, fmt.Sprintf("procs_%d", procs))
		if err := os.Mkdir(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		preregPath := filepath.Join(runDir, "prereg.md")
		if err := os.WriteFile(preregPath, []byte("# WP4 tender determinism prereg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		receiptPath := filepath.Join(runDir, "receipt.json")
		if rc := run([]string{
			"court",
			"--strategy=tender",
			"--hypothesis=H_WP4_DETERMINISM",
			"--prereg=" + preregPath,
			"--stream=" + streamPath,
			"--scratch-trial-log=" + filepath.Join(runDir, "trials.jsonl"),
			"--receipt-out=" + receiptPath,
		}); rc != 1 && rc != exitUncountedPass {
			t.Fatalf("court exit %d", rc)
		}
		receipt, err := os.ReadFile(receiptPath)
		if err != nil {
			t.Fatal(err)
		}
		return outcome{hash: hash, facts: facts, receipt: receipt}
	}
	serial := judgeAt(1)
	parallel := judgeAt(8)
	if serial.hash != parallel.hash {
		t.Fatalf("data sha differs: %s vs %s", serial.hash, parallel.hash)
	}
	if len(serial.facts) == 0 || !reflect.DeepEqual(serial.facts, parallel.facts) {
		t.Fatalf("decoded facts differ between GOMAXPROCS=1 (%d facts) and 8 (%d facts)", len(serial.facts), len(parallel.facts))
	}
	if !bytes.Equal(serial.receipt, parallel.receipt) {
		t.Fatalf("court receipts differ between GOMAXPROCS=1 and 8:\n%s\n---\n%s", serial.receipt, parallel.receipt)
	}
}
