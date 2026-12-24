package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp4BarLine(date timeline.Date, symbol string, open, high, low, closePx int64) string {
	ts := date.KSTMarketCloseMicros()
	return fmt.Sprintf(`{"kind":"bar","date":"%s","event_ts":%d,"available_ts":%d,"received_ts":%d,"symbol":"%s","market":"KRX_KOSPI","bar":{"raw_open":"%d","raw_high":"%d","raw_low":"%d","raw_close":"%d","prev_close":"%d","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		date.ISO(), ts, ts, ts, symbol, open, high, low, closePx, closePx)
}

func wp4JoinLines(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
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
