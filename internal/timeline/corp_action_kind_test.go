package timeline

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestCorpActionKindAllAndRoundTrip(t *testing.T) {
	cases := []struct {
		kind CorpActionKind
		code uint16
		name string
	}{
		{CorpActionCashDividend, 101, "cash_dividend"},
		{CorpActionStockDividend, 102, "stock_dividend"},
		{CorpActionSplit, 103, "split"},
		{CorpActionReverseSplit, 104, "reverse_split"},
		{CorpActionSpinoff, 105, "spinoff"},
		{CorpActionCapitalReduction, 106, "capital_reduction"},
		{CorpActionRightsEntitlement, 107, "rights_entitlement"},
		{CorpActionRightsExercise, 108, "rights_exercise"},
		{CorpActionDelist, 109, "delist"},
		{CorpActionTenderProRata, 110, "tender_pro_rata"},
		{CorpActionAppraisalLock, 111, "appraisal_lock"},
		{CorpActionAppraisalSettle, 112, "appraisal_settle"},
	}

	var kinds []CorpActionKind
	for _, tc := range cases {
		if uint16(tc.kind) != tc.code {
			t.Fatalf("kind %s code got %d want %d", tc.name, tc.kind, tc.code)
		}
		if !tc.kind.Valid() {
			t.Fatalf("expected %s to be Valid()", tc.name)
		}
		if tc.kind.String() != tc.name {
			t.Fatalf("String() got %q want %q", tc.kind.String(), tc.name)
		}
		parsed, err := ParseCorpActionKind(tc.name)
		if err != nil || parsed != tc.kind {
			t.Fatalf("ParseCorpActionKind(%q) got (%v, %v) want %v", tc.name, parsed, err, tc.kind)
		}
		txt, err := tc.kind.MarshalText()
		if err != nil || string(txt) != tc.name {
			t.Fatalf("MarshalText(%v) got (%q, %v)", tc.kind, txt, err)
		}
		var out CorpActionKind
		if err := out.UnmarshalText(txt); err != nil || out != tc.kind {
			t.Fatalf("UnmarshalText(%q) got (%v, %v)", txt, out, err)
		}
		kinds = append(kinds, tc.kind)
	}

	rawJSON, err := json.Marshal(struct {
		Kinds []CorpActionKind `json:"kinds"`
	}{Kinds: kinds})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Kinds []CorpActionKind `json:"kinds"`
	}
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Kinds) != len(kinds) {
		t.Fatalf("decoded len got %d want %d", len(decoded.Kinds), len(kinds))
	}
	for i := range kinds {
		if decoded.Kinds[i] != kinds[i] {
			t.Fatalf("decoded[%d] got %v want %v", i, decoded.Kinds[i], kinds[i])
		}
	}
}

func TestCorpActionKindInvalid(t *testing.T) {
	invalidKinds := []CorpActionKind{0, 100, 113, 999}
	for _, k := range invalidKinds {
		if k.Valid() {
			t.Fatalf("expected %d to be invalid", k)
		}
		if k.String() != "" {
			t.Fatalf("expected empty String() for %d, got %q", k, k.String())
		}
		if _, err := k.MarshalText(); !errors.Is(err, ErrInvalidCorpActionKind) {
			t.Fatalf("expected ErrInvalidCorpActionKind for %d, got %v", k, err)
		}
	}

	invalidTexts := []string{"", "unknown", "CASH_DIVIDEND", " cash_dividend "}
	for _, raw := range invalidTexts {
		if _, err := ParseCorpActionKind(raw); !errors.Is(err, ErrInvalidCorpActionKind) {
			t.Fatalf("ParseCorpActionKind(%q): expected ErrInvalidCorpActionKind, got %v", raw, err)
		}
		var out CorpActionKind
		if err := json.Unmarshal([]byte(`"`+raw+`"`), &out); !errors.Is(err, ErrInvalidCorpActionKind) {
			t.Fatalf("Unmarshal(%q): expected ErrInvalidCorpActionKind, got %v", raw, err)
		}
	}
}
