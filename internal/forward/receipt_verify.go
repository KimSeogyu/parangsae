package forward

import (
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

//go:embed keys/court_pubkeys.json
var embeddedKeyringJSON []byte

//go:embed keys/trial_log_checkpoint.json
var embeddedCheckpointJSON []byte

const (
	MaxReceiptBytes        = 1 << 20
	receiptSignatureDomain = "parangsae:receipt:v2\n"
)

var (
	ErrInvalidReceipt      = errors.New("forward: invalid receipt")
	ErrEmptyKeyring        = errors.New("forward: receipt verification keyring is empty")
	ErrUnknownKeyID        = errors.New("forward: unknown receipt signing key_id")
	ErrRevokedKey          = errors.New("forward: receipt signing key is revoked")
	ErrCheckpointMismatch  = errors.New("forward: trial log does not match embedded checkpoint prefix")
	ErrCodeVersionMismatch = errors.New("forward: receipt code version mismatch")
)

type ReceiptVerifier struct {
	keyring    Keyring
	checkpoint TrialLogCheckpoint
}

func DefaultKeyring() *Keyring {
	var kr Keyring
	if err := json.Unmarshal(embeddedKeyringJSON, &kr); err != nil {
		panic(fmt.Sprintf("forward: corrupt embedded keyring: %v", err))
	}
	return &kr
}

func DefaultTrialLogCheckpoint() *TrialLogCheckpoint {
	var cp TrialLogCheckpoint
	if err := json.Unmarshal(embeddedCheckpointJSON, &cp); err != nil {
		panic(fmt.Sprintf("forward: corrupt embedded checkpoint: %v", err))
	}
	return &cp
}

func DefaultReceiptVerifier() *ReceiptVerifier {
	v, err := NewReceiptVerifier(*DefaultKeyring(), *DefaultTrialLogCheckpoint())
	if err != nil {
		panic(fmt.Sprintf("forward: corrupt embedded verifier config: %v", err))
	}
	return v
}

func NewReceiptVerifier(kr Keyring, cp TrialLogCheckpoint) (*ReceiptVerifier, error) {
	if kr.SchemaVersion != 2 {
		return nil, fmt.Errorf("%w: keyring schema_version=%d", ErrInvalidReceipt, kr.SchemaVersion)
	}
	for _, entry := range kr.Keys {
		if err := validateKeyringEntry(entry); err != nil {
			return nil, err
		}
	}
	if cp.PrefixBytes < 0 || !isLowerHex64(cp.PrefixSHA256) {
		return nil, fmt.Errorf("%w: invalid checkpoint config", ErrCheckpointMismatch)
	}
	cloned := Keyring{SchemaVersion: kr.SchemaVersion, Keys: slices.Clone(kr.Keys)}
	return &ReceiptVerifier{keyring: cloned, checkpoint: cp}, nil
}

func validateKeyringEntry(entry KeyringEntry) error {
	if strings.TrimSpace(entry.KeyID) == "" || entry.KeyID != strings.TrimSpace(entry.KeyID) {
		return fmt.Errorf("%w: invalid keyring key_id %q", ErrInvalidReceipt, entry.KeyID)
	}
	pub, err := base64.StdEncoding.DecodeString(entry.PubKeyBase64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: invalid pubkey for %q", ErrInvalidReceipt, entry.KeyID)
	}
	if _, err := time.Parse(time.RFC3339, entry.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid created_at for %q", ErrInvalidReceipt, entry.KeyID)
	}
	return nil
}

func (k *Keyring) LookupActive(keyID string) ([]byte, error) {
	if k == nil || len(k.Keys) == 0 {
		return nil, ErrEmptyKeyring
	}
	id := strings.TrimSpace(keyID)
	if id == "" {
		return nil, ErrUnknownKeyID
	}
	for _, entry := range k.Keys {
		if entry.KeyID != id {
			continue
		}
		if entry.RevokedAt != nil {
			return nil, fmt.Errorf("%w: %s", ErrRevokedKey, id)
		}
		pub, err := base64.StdEncoding.DecodeString(entry.PubKeyBase64)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: invalid pubkey for %s", ErrInvalidReceipt, id)
		}
		return slices.Clone(pub), nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnknownKeyID, id)
}

func (cp *TrialLogCheckpoint) VerifyFile(path string) error {
	if cp == nil || cp.PrefixBytes < 0 || !isLowerHex64(cp.PrefixSHA256) {
		return ErrCheckpointMismatch
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCheckpointMismatch, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s must be a regular non-symlink file", ErrCheckpointMismatch, path)
	}
	if info.Size() < cp.PrefixBytes {
		return fmt.Errorf("%w: size %d < prefix_bytes %d", ErrCheckpointMismatch, info.Size(), cp.PrefixBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCheckpointMismatch, err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, cp.PrefixBytes)
	if _, err := io.ReadFull(f, buf); err != nil {
		return fmt.Errorf("%w: %w", ErrCheckpointMismatch, err)
	}
	if got := SHA256Bytes(buf); got != cp.PrefixSHA256 {
		return fmt.Errorf("%w: sha256=%s want %s", ErrCheckpointMismatch, got, cp.PrefixSHA256)
	}
	return nil
}

func VerifyReceipt(raw []byte, expected ExpectedCodeVersions, trialLogPath string) (*VerifiedReceiptV2, error) {
	return DefaultReceiptVerifier().Verify(raw, expected, trialLogPath)
}

func (v *ReceiptVerifier) Verify(raw []byte, expected ExpectedCodeVersions, trialLogPath string) (*VerifiedReceiptV2, error) {
	if v == nil {
		return nil, ErrInvalidReceipt
	}
	signed, err := parseStrictSignedReceipt(raw)
	if err != nil {
		return nil, err
	}
	payloadSHA, err := v.verifySignature(signed)
	if err != nil {
		return nil, err
	}
	if err := checkReceiptPayload(signed.Payload, expected); err != nil {
		return nil, err
	}
	if strings.TrimSpace(trialLogPath) != "" {
		if err := v.verifyAgainstTrialLog(signed.Payload, payloadSHA, trialLogPath); err != nil {
			return nil, err
		}
	}
	return &VerifiedReceiptV2{
		Payload:       signed.Payload,
		PayloadSHA256: payloadSHA,
		KeyID:         signed.Payload.KeyID,
	}, nil
}

func (v *ReceiptVerifier) verifySignature(signed SignedReceiptV2) (string, error) {
	if signed.SchemaVersion != 2 || strings.TrimSpace(signed.SignatureBase64) == "" {
		return "", fmt.Errorf("%w: schema_version=2 and signature required", ErrInvalidReceipt)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(signed.SignatureBase64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return "", fmt.Errorf("%w: invalid signature encoding", ErrInvalidReceipt)
	}
	pubKey, err := v.keyring.LookupActive(signed.Payload.KeyID)
	if err != nil {
		return "", err
	}
	if _, err := time.Parse(time.RFC3339, signed.Payload.IssuedAt); err != nil {
		return "", fmt.Errorf("%w: invalid issued_at %q", ErrInvalidReceipt, signed.Payload.IssuedAt)
	}
	rawPayload, err := json.Marshal(signed.Payload)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	canonical, ok := CanonicalJSONBytes(rawPayload)
	if !ok {
		return "", fmt.Errorf("%w: payload canonicalization failed", ErrInvalidReceipt)
	}
	msg := append([]byte(receiptSignatureDomain), canonical...)
	if !ed25519.Verify(pubKey, msg, sigBytes) {
		return "", fmt.Errorf("%w: ed25519 signature verification failed", ErrInvalidReceipt)
	}
	return SHA256Bytes(canonical), nil
}

func (v *ReceiptVerifier) verifyAgainstTrialLog(p ReceiptPayloadV2, payloadSHA, trialLogPath string) error {
	if err := v.checkpoint.VerifyFile(trialLogPath); err != nil {
		return err
	}
	log, err := ReadTrialLog(trialLogPath)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	idx := p.TrialLogAnchor.TrialSeq - len(log.TrialsV1) - 1
	if idx < 0 || idx >= len(log.TrialsV2) {
		return fmt.Errorf("%w: trial_seq=%d absent from trial log", ErrInvalidReceipt, p.TrialLogAnchor.TrialSeq)
	}
	row := log.TrialsV2[idx]
	if row.RecordSHA256 != p.TrialLogAnchor.RecordSHA256 || !row.HoldoutUnlocked || row.Status != "HOLDOUT_UNLOCKED" {
		return fmt.Errorf("%w: trial_log_anchor mismatch at trial_seq=%d", ErrInvalidReceipt, p.TrialLogAnchor.TrialSeq)
	}
	if bindingFromPayload(p) != bindingFromTrialRow(row) {
		return fmt.Errorf("%w: trial log row mismatch at trial_seq=%d", ErrInvalidReceipt, p.TrialLogAnchor.TrialSeq)
	}
	res, ok := log.ResultOf(p.TrialLogAnchor.TrialSeq)
	if !ok || res.UnlockRecordSHA256 != row.RecordSHA256 || res.VerdictStatus != "PROVEN_VALID" || res.VerdictSHA256 != payloadSHA {
		return fmt.Errorf("%w: holdout result mismatch for trial_seq=%d", ErrInvalidReceipt, p.TrialLogAnchor.TrialSeq)
	}
	wantM := CountByAssetClass(log, p.AssetClass, p.TrialLogAnchor.TrialSeq)
	if p.CumulativeTrialsM != res.CumulativeTrialsM || res.CumulativeTrialsM != wantM {
		return fmt.Errorf("%w: cumulative_trials_m=%d res=%d count=%d", ErrInvalidReceipt, p.CumulativeTrialsM, res.CumulativeTrialsM, wantM)
	}
	return nil
}

type trialRowBinding struct {
	hypothesisID        string
	strategyID          string
	selectsByFilings    bool
	canonicalSpecSHA256 string
	preregSHA256        string
	devManifestSHA256   string
	holdoutManifestSHA  string
	holdoutStart        string
	holdoutEnd          string
	assetClass          spec.AssetClass
	reportingCurrency   spec.AssetID
	barInterval         string
	evalReturnInterval  spec.ReturnInterval
	liquidityPolicy     spec.LiquidityPolicy
	maxParticipationBps fixed.Bps
	universeSpecSHA256  string
	courtCodeVersion    string
	strategyCodeSHA256  string
	assetSpecCodeSHA256 string
}

func bindingFromPayload(p ReceiptPayloadV2) trialRowBinding {
	return trialRowBinding{
		hypothesisID:        p.HypothesisID,
		strategyID:          p.StrategyID,
		selectsByFilings:    p.SelectsByFilings,
		canonicalSpecSHA256: p.CanonicalSpecSHA256,
		preregSHA256:        p.PreregSHA256,
		devManifestSHA256:   p.DevManifestSHA256,
		holdoutManifestSHA:  p.HoldoutManifestSHA256,
		holdoutStart:        p.HoldoutStart,
		holdoutEnd:          p.HoldoutEnd,
		assetClass:          p.AssetClass,
		reportingCurrency:   p.ReportingCurrency,
		barInterval:         p.BarInterval,
		evalReturnInterval:  p.EvalReturnInterval,
		liquidityPolicy:     p.LiquidityPolicy,
		maxParticipationBps: p.MaxParticipationBps,
		universeSpecSHA256:  p.UniverseSpecSHA256,
		courtCodeVersion:    p.CourtCodeVersion,
		strategyCodeSHA256:  p.StrategyCodeSHA256,
		assetSpecCodeSHA256: p.AssetSpecCodeSHA256,
	}
}

func bindingFromTrialRow(r TrialRecordV2) trialRowBinding {
	return trialRowBinding{
		hypothesisID:        r.HypothesisID,
		strategyID:          r.StrategyID,
		selectsByFilings:    r.SelectsByFilings,
		canonicalSpecSHA256: r.CanonicalSpecSHA256,
		preregSHA256:        r.PreregSHA256,
		devManifestSHA256:   r.DevManifestSHA256,
		holdoutManifestSHA:  r.HoldoutManifestSHA256,
		holdoutStart:        r.HoldoutStart,
		holdoutEnd:          r.HoldoutEnd,
		assetClass:          r.AssetClass,
		reportingCurrency:   r.ReportingCurrency,
		barInterval:         r.BarInterval,
		evalReturnInterval:  r.EvalReturnInterval,
		liquidityPolicy:     r.LiquidityPolicy,
		maxParticipationBps: r.MaxParticipationBps,
		universeSpecSHA256:  r.UniverseSpecSHA256,
		courtCodeVersion:    r.CourtCodeVersion,
		strategyCodeSHA256:  r.StrategyCodeSHA256,
		assetSpecCodeSHA256: r.AssetSpecCodeSHA256,
	}
}
