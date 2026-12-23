package data

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
)

func bookLine(sequence int) string {
	return fmt.Sprintf(`{"timestamp_us":%d,"is_snapshot":true,"sequence":%d,"bids":[{"price":"99.9","qty":"1"}],"asks":[{"price":"100.1","qty":"1"}]}`+"\n",
		1704207600000000+sequence, sequence)
}

func blankLines(n int64) io.Reader {
	const lineBytes = 1 << 20
	line := strings.Repeat(" ", lineBytes-1) + "\n"
	readers := make([]io.Reader, 0, n/lineBytes+1)
	for ; n >= lineBytes; n -= lineBytes {
		readers = append(readers, strings.NewReader(line))
	}
	return io.MultiReader(append(readers, strings.NewReader(strings.Repeat("\n", int(n))))...)
}

func TestOrderBookJSONLAtSizeLimitLoadsEveryRecord(t *testing.T) {
	first, last := bookLine(1), bookLine(2)
	in := io.MultiReader(strings.NewReader(first), blankLines(maxImportBytes-int64(len(first)+len(last))), strings.NewReader(last))
	stream, err := LoadOrderBookL2JSONL(in, "AAPL", instrument.MarketUS)
	if err != nil {
		t.Fatalf("input of exactly %d bytes: %v", maxImportBytes, err)
	}
	if stream.Len() != 2 {
		t.Fatalf("Len = %d, want 2", stream.Len())
	}
}

func TestOrderBookJSONLOverSizeLimitIsRefused(t *testing.T) {
	first, last := bookLine(1), bookLine(2)
	cases := []struct {
		name    string
		padding int64
		tail    string
	}{
		{"one byte over", maxImportBytes + 1 - int64(len(first)), ""},
		{"record after the limit", maxImportBytes + 1 - int64(len(first)), last},
		{"record cut by the limit", maxImportBytes - int64(len(first)) - 10, last},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := io.MultiReader(strings.NewReader(first), blankLines(tc.padding), strings.NewReader(tc.tail))
			_, err := LoadOrderBookL2JSONL(in, "AAPL", instrument.MarketUS)
			if !errors.Is(err, ErrInvalidCSV) || !strings.Contains(err.Error(), "input exceeds 67108864 bytes") {
				t.Fatalf("err = %v, want the input size limit error", err)
			}
		})
	}
}
