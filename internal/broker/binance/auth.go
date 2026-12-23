package binance

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func parseEd25519PrivateKey(raw string) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty ed25519 private key")
	}
	if strings.Contains(trimmed, "-----BEGIN") {
		block, _ := pem.Decode([]byte(trimmed))
		if block == nil {
			return nil, errors.New("invalid PEM ed25519 private key")
		}
		return parseEd25519DEROrRaw(block.Bytes)
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 ed25519 private key: %w", err)
	}
	return parseEd25519DEROrRaw(decoded)
}

func parseEd25519DEROrRaw(b []byte) (ed25519.PrivateKey, error) {
	if len(b) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(b), nil
	}
	if len(b) == ed25519.PrivateKeySize {
		cp := make([]byte, ed25519.PrivateKeySize)
		copy(cp, b)
		return ed25519.PrivateKey(cp), nil
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("parse pkcs8 ed25519 private key: %w", err)
	}
	edKey, ok := keyAny.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("pkcs8 key is not ed25519")
	}
	return edKey, nil
}

func (c *Client) timestampMs() int64 {
	return c.now().UnixMilli() + c.timeOffsetMs.Load()
}

func (c *Client) signParams(params url.Values) (string, string) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("timestamp", strconv.FormatInt(c.timestampMs(), 10))
	if c.cfg.RecvWindowMs > 0 {
		params.Set("recvWindow", strconv.FormatInt(c.cfg.RecvWindowMs, 10))
	}
	payload := params.Encode()
	sig := c.computeSignature(payload)
	return payload + "&signature=" + url.QueryEscape(sig), sig
}

func (c *Client) computeSignature(payload string) string {
	if len(c.edKey) > 0 {
		sig := ed25519.Sign(c.edKey, []byte(payload))
		return base64.StdEncoding.EncodeToString(sig)
	}
	mac := hmac.New(sha256.New, []byte(c.cfg.APISecret))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}
