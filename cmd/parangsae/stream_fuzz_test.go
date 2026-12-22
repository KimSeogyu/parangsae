package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func FuzzDecodeStreamJSONL(f *testing.F) {
	for _, seed := range []string{
		"{\"kind\":\"bar\",\"date\":\"2022-01-03\",\"event_ts\":1641191400000000,\"available_ts\":1641191400000000,\"received_ts\":1641191400000000,\"symbol\":\"069500\",\"market\":\"KRX_ETF\",\"bar\":{\"raw_open\":\"40050\",\"raw_high\":\"40345\",\"raw_low\":\"39825\",\"raw_close\":\"39965\",\"prev_close\":\"39870\",\"volume\":\"4923712\",\"is_halted\":false,\"is_delisted\":false,\"verified_raw\":true}}\n",
		"{\"kind\":\"corp_action\",\"date\":\"2023-04-14\",\"event_ts\":1681430400000000,\"available_ts\":1681430400000000,\"received_ts\":1681430400000000,\"symbol\":\"003200\",\"market\":\"KRX_KOSPI\",\"corp_action\":{\"action_kind\":\"SPLIT\",\"num\":10,\"den\":1,\"cash_per_share\":\"12970\",\"tax_bps\":0}}\n",
		"{\"kind\":\"bar\"}\n{}\n",
		"\n\n",
		"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		stream, hash, err := DecodeStreamJSONL(bytes.NewReader(raw))
		if err != nil {
			if stream != nil || hash != "" {
				t.Fatalf("failed decode returned stream=%v hash=%q with error %v", stream != nil, hash, err)
			}
			return
		}
		if stream == nil {
			t.Fatal("successful decode returned a nil stream")
		}
		sum := sha256.Sum256(raw)
		if want := hex.EncodeToString(sum[:]); hash != want {
			t.Fatalf("data hash %s does not cover the full input (want %s)", hash, want)
		}
	})
}
