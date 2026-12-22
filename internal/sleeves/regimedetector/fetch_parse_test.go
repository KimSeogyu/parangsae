package regimedetector

import "testing"

func TestFetchBinanceFundingRangeRejectsMalformedNumbers(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{
			name:    "malformed mark price",
			payload: `[{"symbol":"BTCUSDT","fundingTime":1766102400000,"fundingRate":"0.00010000","markPrice":"x"}]`,
		},
		{
			name:    "malformed funding rate",
			payload: `[{"symbol":"BTCUSDT","fundingTime":1766102400000,"fundingRate":"x","markPrice":"88000.10"}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := stubPayloadClient(t, tc.payload, "fapi.binance.com")
			pts, err := FetchBinanceFundingRange(client, BinanceFundingRequest{Symbol: "BTCUSDT", StartMS: 1766102300000, EndMS: 1766102500000, DevMode: false})
			if err == nil {
				t.Fatalf("malformed funding row must fail, got %+v", pts)
			}
		})
	}
}

func TestFetchBinanceFundingRangeKeepsRowsWithoutMarkPrice(t *testing.T) {
	payload := `[{"symbol":"BTCUSDT","fundingTime":1766102400000,"fundingRate":"0.00010000","markPrice":""}]`
	client := stubPayloadClient(t, payload, "fapi.binance.com")
	pts, err := FetchBinanceFundingRange(client, BinanceFundingRequest{Symbol: "BTCUSDT", StartMS: 1766102300000, EndMS: 1766102500000, DevMode: false})
	if err != nil {
		t.Fatalf("row without mark price must be kept: %v", err)
	}
	if len(pts) != 1 || pts[0].Rate != 0.0001 || pts[0].MarkPrice != 0 {
		t.Fatalf("unexpected funding points: %+v", pts)
	}
}

func TestFetchBinancePremiumIndexRejectsMalformedLastFundingRate(t *testing.T) {
	payload := `{"symbol":"BTCUSDT","markPrice":"88010.5","indexPrice":"88000.0","lastFundingRate":"x","time":1766102400000}`
	client := stubPayloadClient(t, payload, "fapi.binance.com")
	bp, err := FetchBinancePremiumIndex(client, "BTCUSDT")
	if err == nil {
		t.Fatalf("malformed lastFundingRate must fail, got %+v", bp)
	}
}
