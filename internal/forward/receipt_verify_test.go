package forward

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func testSignerAndKeyring(t *testing.T, keyID string, revokedAt *string) (ed25519.PrivateKey, Keyring) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	kr := Keyring{
		SchemaVersion: 2,
		Keys: []KeyringEntry{{
			KeyID:        keyID,
			PubKeyBase64: base64.StdEncoding.EncodeToString(pub),
			CreatedAt:    "2026-12-01T00:00:00Z",
			RevokedAt:    revokedAt,
		}},
	}
	return priv, kr
}

func testPayloadV2(t *testing.T, keyID string, anchor *TrialLogAnchor) ReceiptPayloadV2 {
	t.Helper()
	sym := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDBinance, AccountID: "spot"}
	return ReceiptPayloadV2{
		Track:              "alpha",
		VerdictStatus:      "PROVEN_VALID",
		PropositionsPassed: []string{"P1", "P2", "P3", "P4"},
		Propositions: []PropositionSummary{
			{ID: "P1", Passed: true, Summary: "ok"},
			{ID: "P2", Passed: true, Summary: "ok"},
			{ID: "P3", Passed: true, Summary: "ok"},
			{ID: "P4", Passed: true, Summary: "ok"},
		},
		Metrics: ReceiptMetrics{
			FinalEquity: "105000",
			NetExcess:   "4500",
			RFEnd:       "100500",
			Sharpe:      "2.1",
			DSR:         "0.99",
			MaxDrawdown: "0.02",
			WinRate:     "0.6",
			PnLHHI:      "0.5",
			TradeCount:  10,
			FillCount:   20,
		},
		HoldoutMetrics: &ReceiptMetrics{
			FinalEquity: "108000",
			NetExcess:   "7500",
			RFEnd:       "100500",
			Sharpe:      "2.3",
			DSR:         "0.99",
			MaxDrawdown: "0.01",
			WinRate:     "0.7",
			PnLHHI:      "0.5",
			TradeCount:  8,
			FillCount:   16,
		},
		CumulativeTrialsM:       1,
		HypothesisID:            "H-2026-01",
		StrategyID:              "crypto_funding_carry_v1",
		CanonicalSpecSHA256:     strings.Repeat("1", 64),
		CourtCodeVersion:        CourtCodeVersion,
		StrategyCodeSHA256:      strings.Repeat("2", 64),
		PreregSHA256:            strings.Repeat("3", 64),
		DevManifestSHA256:       strings.Repeat("4", 64),
		HoldoutManifestSHA256:   strings.Repeat("5", 64),
		TrialLogAnchor:          anchor,
		UniverseSpecSHA256:      strings.Repeat("6", 64),
		AssetClass:              spec.AssetCryptoSpotPerp,
		Universe:                []spec.InstrumentID{sym},
		InstrumentRealms:        map[spec.InstrumentID]spec.Realm{sym: realm},
		InitialCapital:          map[spec.Realm]map[spec.AssetID]string{realm: {spec.AssetUSDT: "100000"}},
		InitialCapitalReporting: "100000",
		ReportingCurrency:       spec.AssetUSDT,
		BarInterval:             "1h",
		EvalReturnInterval:      spec.ReturnInterval1D,
		LiquidityPolicy:         spec.LiquidityVolumeCap,
		MaxParticipationBps:     fixed.MustBps(1000),
		QuarantinedDisclosures:  []QuarantinedDisclosureMeta{},
		HoldoutStart:            "2026-01-01",
		HoldoutEnd:              "2026-12-24",
		KeyID:                   keyID,
		IssuedAt:                "2026-12-24T12:00:00Z",
	}
}

func signTestReceipt(t *testing.T, priv ed25519.PrivateKey, payload ReceiptPayloadV2) ([]byte, string) {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	canon, ok := CanonicalJSONBytes(rawPayload)
	if !ok {
		t.Fatal("canonicalization failed")
	}
	msg := append([]byte(receiptSignatureDomain), canon...)
	sig := ed25519.Sign(priv, msg)
	env := SignedReceiptV2{
		SchemaVersion:   2,
		Payload:         payload,
		SignatureBase64: base64.StdEncoding.EncodeToString(sig),
	}
	out, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return out, SHA256Bytes(canon)
}

func TestDefaultEmbeddedKeyringAndCheckpointFailClosed(t *testing.T) {
	kr := DefaultKeyring()
	if kr.SchemaVersion != 2 || len(kr.Keys) != 0 {
		t.Fatalf("unexpected default keyring: %+v", kr)
	}
	if _, err := kr.LookupActive("any"); !errors.Is(err, ErrEmptyKeyring) {
		t.Fatalf("expected ErrEmptyKeyring, got %v", err)
	}
	cp := DefaultTrialLogCheckpoint()
	if cp.PrefixBytes != 13806 || len(cp.PrefixSHA256) != 64 {
		t.Fatalf("unexpected default checkpoint: %+v", cp)
	}
	if err := cp.VerifyFile("../../research/prereg/trials.jsonl"); err != nil {
		t.Fatalf("committed trials.jsonl must match embedded checkpoint: %v", err)
	}

	priv, testKR := testSignerAndKeyring(t, "k1", nil)
	_ = testKR
	raw, _ := signTestReceipt(t, priv, testPayloadV2(t, "k1", &TrialLogAnchor{
		TrialSeq:     1,
		RecordSHA256: strings.Repeat("a", 64),
		Canonical:    true,
	}))
	expected := ExpectedCodeVersions{Court: CourtCodeVersion, Strategy: strings.Repeat("2", 64)}
	if _, err := VerifyReceipt(raw, expected, ""); !errors.Is(err, ErrEmptyKeyring) {
		t.Fatalf("DefaultReceiptVerifier must reject when keyring is empty, got %v", err)
	}
}

func TestReceiptVerifierValidAndCrossCheckedAgainstTrialLog(t *testing.T) {
	committed, err := os.ReadFile("../../research/prereg/trials.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "trials.jsonl")
	if err := os.WriteFile(logPath, committed, 0o600); err != nil {
		t.Fatal(err)
	}
	pTmp := testPayloadV2(t, "court-2026", nil)
	anchor, err := RecordTrialV2(logPath, TrialRecordV2{
		AssetClass:            pTmp.AssetClass,
		HypothesisID:          pTmp.HypothesisID,
		StrategyID:            pTmp.StrategyID,
		CanonicalSpecSHA256:   pTmp.CanonicalSpecSHA256,
		PreregSHA256:          pTmp.PreregSHA256,
		DevManifestSHA256:     pTmp.DevManifestSHA256,
		HoldoutUnlocked:       true,
		HoldoutManifestSHA256: pTmp.HoldoutManifestSHA256,
		HoldoutStart:          pTmp.HoldoutStart,
		HoldoutEnd:            pTmp.HoldoutEnd,
		ReportingCurrency:     pTmp.ReportingCurrency,
		BarInterval:           pTmp.BarInterval,
		EvalReturnInterval:    pTmp.EvalReturnInterval,
		LiquidityPolicy:       pTmp.LiquidityPolicy,
		MaxParticipationBps:   pTmp.MaxParticipationBps,
		UniverseSpecSHA256:    pTmp.UniverseSpecSHA256,
		CourtCodeVersion:      pTmp.CourtCodeVersion,
		StrategyCodeSHA256:    pTmp.StrategyCodeSHA256,
		Status:                "HOLDOUT_UNLOCKED",
		Date:                  "2026-12-24",
	}, true)
	if err != nil || anchor.TrialSeq != 10 {
		t.Fatalf("anchor=%+v err=%v", anchor, err)
	}

	priv, kr := testSignerAndKeyring(t, "court-2026", nil)
	payload := testPayloadV2(t, "court-2026", &anchor)
	raw, verdictSHA := signTestReceipt(t, priv, payload)

	if _, err := RecordHoldoutResultV2(logPath, HoldoutResultV2{
		ResultOfSeq:        anchor.TrialSeq,
		UnlockRecordSHA256: anchor.RecordSHA256,
		VerdictStatus:      "PROVEN_VALID",
		VerdictSHA256:      verdictSHA,
		PropositionsPassed: []string{"P1", "P2", "P3", "P4"},
		CumulativeTrialsM:  1,
		Date:               "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}

	v, err := NewReceiptVerifier(kr, *DefaultTrialLogCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := ExpectedCodeVersions{Court: CourtCodeVersion, Strategy: strings.Repeat("2", 64)}
	got, err := v.Verify(raw, expected, logPath)
	if err != nil {
		t.Fatalf("Verify valid receipt failed: %v", err)
	}
	if got.KeyID != "court-2026" || got.PayloadSHA256 != verdictSHA {
		t.Fatalf("unexpected verified receipt: %+v", got)
	}
}

func TestReceiptVerifierRejectsRevokedUnknownTamperedAndStrictJSON(t *testing.T) {
	priv, kr := testSignerAndKeyring(t, "court-2026", nil)
	revokedTime := "2026-12-25T00:00:00Z"
	revPriv, revKR := testSignerAndKeyring(t, "court-revoked", &revokedTime)
	cp := *DefaultTrialLogCheckpoint()
	expected := ExpectedCodeVersions{Court: CourtCodeVersion, Strategy: strings.Repeat("2", 64)}

	anchor := &TrialLogAnchor{TrialSeq: 1, RecordSHA256: strings.Repeat("a", 64), Canonical: true}
	v, err := NewReceiptVerifier(kr, cp)
	if err != nil {
		t.Fatal(err)
	}
	revV, err := NewReceiptVerifier(revKR, cp)
	if err != nil {
		t.Fatal(err)
	}

	revRaw, _ := signTestReceipt(t, revPriv, testPayloadV2(t, "court-revoked", anchor))
	if _, err := revV.Verify(revRaw, expected, ""); !errors.Is(err, ErrRevokedKey) {
		t.Fatalf("revoked key must be rejected even if issued_at < revoked_at, got %v", err)
	}

	unknownRaw, _ := signTestReceipt(t, priv, testPayloadV2(t, "unknown-key", anchor))
	if _, err := v.Verify(unknownRaw, expected, ""); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("expected ErrUnknownKeyID, got %v", err)
	}

	validRaw, _ := signTestReceipt(t, priv, testPayloadV2(t, "court-2026", anchor))
	if _, err := v.Verify(validRaw, ExpectedCodeVersions{Court: strings.Repeat("9", 64), Strategy: expected.Strategy}, ""); !errors.Is(err, ErrCodeVersionMismatch) {
		t.Fatalf("expected ErrCodeVersionMismatch, got %v", err)
	}

	tampered := bytes.Replace(validRaw, []byte(`"4500"`), []byte(`"9999"`), 1)
	if _, err := v.Verify(tampered, expected, ""); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("tampered payload must fail with ErrInvalidReceipt, got %v", err)
	}

	for name, badPayload := range map[string]func(*ReceiptPayloadV2){
		"etf_lp":         func(p *ReceiptPayloadV2) { p.LiquidityPolicy = spec.LiquidityETFLP },
		"auto_liquidity": func(p *ReceiptPayloadV2) { p.LiquidityPolicy = spec.LiquidityAuto },
		"dev_pass":       func(p *ReceiptPayloadV2) { p.VerdictStatus = "DEV_PASS" },
		"us_equity":      func(p *ReceiptPayloadV2) { p.AssetClass = spec.AssetUSEquity },
		"zero_excess":    func(p *ReceiptPayloadV2) { p.HoldoutMetrics.NetExcess = "0" },
		"zero_fills":     func(p *ReceiptPayloadV2) { p.HoldoutMetrics.FillCount = 0 },
		"scratch_anchor": func(p *ReceiptPayloadV2) { p.TrialLogAnchor.Canonical = false },
	} {
		p := testPayloadV2(t, "court-2026", anchor)
		badPayload(&p)
		rawBad, _ := signTestReceipt(t, priv, p)
		if _, err := v.Verify(rawBad, expected, ""); !errors.Is(err, ErrInvalidReceipt) {
			t.Errorf("%s: expected ErrInvalidReceipt, got %v", name, err)
		}
	}

	strictCases := map[string][]byte{
		"empty":         nil,
		"oversized":     bytes.Repeat([]byte(" "), MaxReceiptBytes+1),
		"dup_exact":     append(bytes.TrimSuffix(validRaw, []byte("}")), []byte(`,"schema_version":2}`+"\n")...),
		"dup_fold":      append(bytes.TrimSuffix(validRaw, []byte("}")), []byte(`,"Schema_Version":2}`+"\n")...),
		"dup_kelvin":    []byte(`{"k":1,"\u212a":2}`),
		"unknown_field": append(bytes.TrimSuffix(validRaw, []byte("}")), []byte(`,"extra_field":1}`+"\n")...),
		"trailing":      append(append([]byte{}, validRaw...), []byte("{}")...),
		"deep_nesting":  append(bytes.Repeat([]byte(`{"a":`), 66), append([]byte("1"), bytes.Repeat([]byte("}"), 66)...)...),
	}
	for name, rawBad := range strictCases {
		if _, err := v.Verify(rawBad, expected, ""); !errors.Is(err, ErrInvalidReceipt) {
			t.Errorf("strict %s: expected ErrInvalidReceipt, got %v", name, err)
		}
	}
}

func TestCheckpointVerifyFileAndMemoryFactFactory(t *testing.T) {
	dir := t.TempDir()
	cp := TrialLogCheckpoint{PrefixBytes: 5, PrefixSHA256: SHA256Bytes([]byte("hello"))}
	good := filepath.Join(dir, "good.jsonl")
	if err := os.WriteFile(good, []byte("hello world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cp.VerifyFile(good); err != nil {
		t.Fatalf("valid prefix failed: %v", err)
	}
	short := filepath.Join(dir, "short.jsonl")
	if err := os.WriteFile(short, []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cp.VerifyFile(short); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("short file expected ErrCheckpointMismatch, got %v", err)
	}
	sym := filepath.Join(dir, "sym.jsonl")
	if err := os.Symlink(good, sym); err != nil {
		t.Fatal(err)
	}
	if err := cp.VerifyFile(sym); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("symlink expected ErrCheckpointMismatch, got %v", err)
	}

	tok, err := NewHoldoutUnlockToken(strings.Repeat("1", 64), "H1", spec.AssetCryptoSpotPerp, strings.Repeat("2", 64))
	if err != nil {
		t.Fatal(err)
	}
	if tok.PreregSHA256() != strings.Repeat("1", 64) || tok.HypothesisID() != "H1" || tok.AssetClass() != spec.AssetCryptoSpotPerp || tok.HoldoutManifestSHA256() != strings.Repeat("2", 64) {
		t.Fatalf("unexpected token metadata")
	}
	if err := tok.Consume(strings.Repeat("3", 64)); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("expected ErrHashMismatch, got %v", err)
	}
	if err := tok.Consume(strings.Repeat("2", 64)); err != nil {
		t.Fatal(err)
	}
	if err := tok.Consume(strings.Repeat("2", 64)); !errors.Is(err, ErrHoldoutTokenConsumed) {
		t.Fatalf("expected ErrHoldoutTokenConsumed, got %v", err)
	}

	f1 := timeline.NewBarFact(timeline.Timestamps{SourceEvent: 100, SourceAvailable: 100, LocalReceived: 100, IngestSeq: 1}, 1, timeline.BarPayload{Open: fixed.Int128FromRaw(10)})
	f2 := timeline.NewBarFact(timeline.Timestamps{SourceEvent: 200, SourceAvailable: 200, LocalReceived: 200, IngestSeq: 2}, 2, timeline.BarPayload{Open: fixed.Int128FromRaw(20)})
	meta := ManifestMeta{Split: "dev", AssetClass: spec.AssetCryptoSpotPerp, TradableInstrumentKeys: []uint32{1, 2}}
	fac := NewMemoryFactIteratorFactory([]timeline.Fact{f2, f1}, meta)
	defer func() { _ = fac.Close() }()

	gotMeta, err := fac.InspectManifest("")
	if err != nil || len(gotMeta.TradableInstrumentKeys) != 2 {
		t.Fatalf("InspectManifest: %+v err=%v", gotMeta, err)
	}
	if _, _, err := fac.OpenHoldout(tok, "", RangeFilter{}); !errors.Is(err, ErrHoldoutUnsupported) {
		t.Fatalf("OpenHoldout expected ErrHoldoutUnsupported, got %v", err)
	}
	it, _, err := fac.Open("", RangeFilter{MinAvailUs: 100, MaxAvailUs: 150, Kinds: []timeline.FactKind{timeline.FactBar}, InstrumentKeys: []uint32{1}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = it.Close() }()
	nextF, ok := it.Next()
	if !ok || nextF.InstrumentKey != 1 || it.Err() != nil {
		t.Fatalf("unexpected iterator item: %+v ok=%v err=%v", nextF, ok, it.Err())
	}
	if _, ok := it.Next(); ok {
		t.Fatalf("expected end of filtered iterator")
	}
}
