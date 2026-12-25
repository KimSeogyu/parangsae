package court

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func TestReceiptRecordsQuarantinedDisclosures(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev_clean.manifest.json", devFacts, devMeta)

	qMeta := devMeta
	qMeta.QuarantinedDisclosures = []forward.QuarantinedDisclosureMeta{{
		RceptNo:      "20240102000001",
		Family:       "buyback",
		UnreadFields: []string{"amount", "shares"},
	}}
	fac.addDataset("dev_quarantine.manifest.json", devFacts, qMeta)

	reqClean := defaultCourtTestRequest(t, fac, "dev_clean.manifest.json")
	vClean, err := Judge(context.Background(), reqClean)
	if err != nil {
		t.Fatal(err)
	}
	if len(vClean.QuarantinedDisclosures) != 0 {
		t.Fatalf("expected 0 quarantined disclosures, got %+v", vClean.QuarantinedDisclosures)
	}
	rawClean, err := MarshalVerdictJSON(vClean)
	if err != nil {
		t.Fatal(err)
	}
	var mClean map[string]any
	if err := json.Unmarshal(rawClean, &mClean); err != nil {
		t.Fatal(err)
	}
	payloadClean := mClean["payload"].(map[string]any)
	arr, ok := payloadClean["quarantined_disclosures"].([]any)
	if !ok || len(arr) != 0 {
		t.Fatalf("empty quarantined_disclosures must serialize as [], got %T %v", payloadClean["quarantined_disclosures"], payloadClean["quarantined_disclosures"])
	}

	reqQ := defaultCourtTestRequest(t, fac, "dev_quarantine.manifest.json")
	vQ, err := Judge(context.Background(), reqQ)
	if err != nil {
		t.Fatal(err)
	}
	if len(vQ.QuarantinedDisclosures) != 1 || vQ.QuarantinedDisclosures[0].RceptNo != "20240102000001" {
		t.Fatalf("expected 1 quarantined disclosure in verdict, got %+v", vQ.QuarantinedDisclosures)
	}
}
