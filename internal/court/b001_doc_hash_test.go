package court

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"parangsae/internal/event"
	"parangsae/internal/event/mezzanine"
)

func payloadDigest(payload any) string {
	h := sha256.New()
	hashFactPayload(h, payload)
	return hex.EncodeToString(h.Sum(nil))
}

func TestStreamHashCoversParsedB001Fields(t *testing.T) {
	cases := []struct {
		name         string
		base, change any
	}{
		{"mezzanine_floor_price", mezzanine.Doc{RceptNo: "20241231000001"}, mezzanine.Doc{RceptNo: "20241231000001", FloorPrice: 1_041}},
		{"unread_fields", event.ParsedDisclosure{RceptNo: "20241231000001"}, event.ParsedDisclosure{RceptNo: "20241231000001", Unread: "principal"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if payloadDigest(tc.base) == payloadDigest(tc.change) {
				t.Fatal("changing the field must change the canonical stream hash")
			}
		})
	}
}
