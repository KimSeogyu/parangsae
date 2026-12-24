package streamjsonl

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const plainBarExample = `{"kind":"bar","date":"2022-01-03","event_ts":1641191400000000,"available_ts":1641191400000000,"received_ts":1641191400000000,"symbol":"069500","market":"KRX_ETF","bar":{"raw_open":"40050","raw_high":"40345.5","raw_low":"39825","raw_close":"39965","prev_close":"39870","volume":"4923712","is_halted":false,"is_delisted":false,"verified_raw":true}}`

func mustPrice(t *testing.T, units int64) fixed.Price {
	t.Helper()
	px, err := fixed.PriceFromInt(units)
	if err != nil {
		t.Fatal(err)
	}
	return px
}

func assertPlainBarAgreesWithJSON(t *testing.T, line string) bool {
	t.Helper()
	plain, ok := decodePlainBarLine([]byte(line))
	if !ok {
		return false
	}
	want, err := decodeJSON([]byte(line))
	if err != nil {
		t.Fatalf("plain decoder accepted a line encoding/json rejects with %v:\n%s", err, line)
	}
	if !reflect.DeepEqual(plain, want) {
		t.Fatalf("plain decoder read %+v / %+v, encoding/json %+v / %+v:\n%s", plain, plain.Bar, want, want.Bar, line)
	}
	return true
}

func TestPlainBarDecoderReadsEveryBarTheCollectorWrites(t *testing.T) {
	t.Parallel()
	day := timeline.MakeDate(2024, time.December, 30)
	for _, market := range []instrument.Market{instrument.MarketKRXETF, instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketUS} {
		for _, flag := range []bool{false, true} {
			rec, err := BarRecord(pit.MarketBar{
				Date: day, Symbol: "069500", Market: market, RawOpen: mustPrice(t, 100), RawHigh: mustPrice(t, 120), RawLow: mustPrice(t, 90), RawClose: mustPrice(t, 110),
				PrevClose: mustPrice(t, 99), IsHalted: flag, IsDelisted: flag, VerifiedRaw: !flag,
			})
			if err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if !assertPlainBarAgreesWithJSON(t, string(line)) {
				t.Fatalf("a collected bar fell back to encoding/json:\n%s", line)
			}
		}
	}
}

func TestPlainBarDecoderNeverDisagreesWithJSON(t *testing.T) {
	t.Parallel()
	if !assertPlainBarAgreesWithJSON(t, plainBarExample) {
		t.Fatal("the example bar must be plain")
	}
	odd := []string{
		plainBarExample + " ", plainBarExample + "{}", strings.TrimSuffix(plainBarExample, "}"), strings.Replace(plainBarExample, ":", ": ", 1),
		strings.Replace(plainBarExample, `"40050"`, `"-1"`, 1), strings.Replace(plainBarExample, `"40050"`, `null`, 1),
		strings.Replace(plainBarExample, `"40050"`, `"4\u0030050"`, 1), strings.Replace(plainBarExample, "1641191400000000", "0", 1),
		strings.Replace(plainBarExample, "1641191400000000", "01641191400000000", 1), strings.Replace(plainBarExample, "1641191400000000", "1.5", 1),
		strings.Replace(plainBarExample, "2022-01-03", "2022-02-30", 1), strings.Replace(plainBarExample, "2022-01-03", "", 1),
		strings.Replace(plainBarExample, "}}", `,"interval":2}}`, 1), strings.Replace(plainBarExample, "}}", `,"unknown":2}}`, 1),
	}
	for _, line := range odd {
		if assertPlainBarAgreesWithJSON(t, line) {
			t.Errorf("an unusual line must be left to encoding/json:\n%s", line)
		}
	}
	rng := rand.New(rand.NewPCG(6, 28))
	alphabet := []byte(`0123456789.,-+"\{}:truefalsn eE` + "\t\x00\xff")
	plain := 0
	for range 200_000 {
		line := []byte(plainBarExample)
		for range 1 + rng.IntN(2) {
			i := rng.IntN(len(line))
			switch rng.IntN(3) {
			case 0:
				line[i] = alphabet[rng.IntN(len(alphabet))]
			case 1:
				line = append(line[:i], line[i+1:]...)
			case 2:
				line = append(line[:i], append([]byte{alphabet[rng.IntN(len(alphabet))]}, line[i:]...)...)
			}
		}
		if assertPlainBarAgreesWithJSON(t, string(line)) {
			plain++
		}
	}
	if plain < 1000 {
		t.Fatalf("only %d edited lines stayed plain, the comparison is vacuous", plain)
	}
}
