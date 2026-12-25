package forward

type ReceiptSigner interface {
	KeyID() string
	PublicKey() []byte
	Sign(signingInput []byte) (sig []byte, err error)
}
