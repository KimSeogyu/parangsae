package court

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

const receiptSignatureDomain = "parangsae:receipt:v2\n"

type preparedSignature struct {
	payload   forward.ReceiptPayloadV2
	canonical []byte
	sha256    string
}

func canonicalReceiptPayload(payload forward.ReceiptPayloadV2) ([]byte, string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	canonical, ok := forward.CanonicalJSONBytes(raw)
	if !ok {
		return nil, "", errors.New("court: receipt payload canonicalization failed")
	}
	return canonical, forward.SHA256Bytes(canonical), nil
}

func verifySignerInKeyring(signer forward.ReceiptSigner, kr *forward.Keyring) error {
	if signer == nil {
		return ErrMissingReceiptSigner
	}
	if kr == nil {
		kr = forward.DefaultKeyring()
	}
	pub, err := kr.LookupActive(signer.KeyID())
	if err != nil {
		return fmt.Errorf("court: signing key %q not active in keyring: %w", signer.KeyID(), err)
	}
	if !bytes.Equal(pub, signer.PublicKey()) {
		return fmt.Errorf("court: signing key %q public key does not match keyring", signer.KeyID())
	}
	return nil
}

func prepareSignedPayload(signer forward.ReceiptSigner, payload forward.ReceiptPayloadV2, now time.Time) (preparedSignature, error) {
	if signer == nil {
		return preparedSignature{}, ErrMissingReceiptSigner
	}
	payload.KeyID = signer.KeyID()
	payload.IssuedAt = now.UTC().Format(time.RFC3339)
	canonical, sha, err := canonicalReceiptPayload(payload)
	if err != nil {
		return preparedSignature{}, err
	}
	return preparedSignature{payload: payload, canonical: canonical, sha256: sha}, nil
}

func signCanonicalReceipt(signer forward.ReceiptSigner, prep preparedSignature) (*forward.SignedReceiptV2, error) {
	msg := append([]byte(receiptSignatureDomain), prep.canonical...)
	sig, err := signer.Sign(msg)
	if err != nil {
		return nil, fmt.Errorf("court: sign receipt: %w", err)
	}
	return &forward.SignedReceiptV2{
		SchemaVersion:   2,
		Payload:         prep.payload,
		SignatureBase64: base64.StdEncoding.EncodeToString(sig),
	}, nil
}

func unsignedReceipt(payload forward.ReceiptPayloadV2) *forward.SignedReceiptV2 {
	payload.KeyID = ""
	payload.IssuedAt = ""
	return &forward.SignedReceiptV2{
		SchemaVersion: 2,
		Payload:       payload,
	}
}
