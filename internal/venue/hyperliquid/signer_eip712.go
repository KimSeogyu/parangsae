package hyperliquid

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

type WireSignature struct {
	R string `json:"r"`
	S string `json:"s"`
	V int    `json:"v"`
}

type SignActionReq struct {
	Env            spec.Env
	MsgpackAction  []byte
	Nonce          uint64
	VaultBytes     []byte
	ExpiresAfterMs uint64
}

func keccak256(chunks ...[]byte) [32]byte {
	h := sha3.NewLegacyKeccak256()
	for _, c := range chunks {
		_, _ = h.Write(c)
	}
	var out [32]byte
	_ = h.Sum(out[:0])
	return out
}

func ConnectionID(req SignActionReq) [32]byte {
	var buf []byte
	buf = append(buf, req.MsgpackAction...)
	var nb [8]byte
	binary.BigEndian.PutUint64(nb[:], req.Nonce)
	buf = append(buf, nb[:]...)
	if len(req.VaultBytes) == 20 {
		buf = append(buf, 0x01)
		buf = append(buf, req.VaultBytes...)
	} else {
		buf = append(buf, 0x00)
	}
	if req.ExpiresAfterMs > 0 {
		buf = append(buf, 0x00)
		var eb [8]byte
		binary.BigEndian.PutUint64(eb[:], req.ExpiresAfterMs)
		buf = append(buf, eb[:]...)
	}
	return keccak256(buf)
}

func PhantomAgentDigest(env spec.Env, connID [32]byte) ([32]byte, error) {
	var source string
	switch env {
	case spec.EnvLive:
		source = "a"
	case spec.EnvPaper:
		source = "b"
	default:
		return [32]byte{}, fmt.Errorf("%w: unsupported env %q for signing", ErrInvalidConfig, env)
	}
	domainType := keccak256([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"))
	nameHash := keccak256([]byte("Exchange"))
	versionHash := keccak256([]byte("1"))
	var chainID [32]byte
	binary.BigEndian.PutUint64(chainID[24:], 1337)
	var zeroAddr [32]byte
	domainSep := keccak256(domainType[:], nameHash[:], versionHash[:], chainID[:], zeroAddr[:])

	agentType := keccak256([]byte("Agent(string source,bytes32 connectionId)"))
	sourceHash := keccak256([]byte(source))
	structHash := keccak256(agentType[:], sourceHash[:], connID[:])
	return keccak256([]byte{0x19, 0x01}, domainSep[:], structHash[:]), nil
}

func SignL1Action(privKeyHex string, req SignActionReq) (WireSignature, [32]byte, error) {
	keyBytes, err := parsePrivateKeyHex(privKeyHex)
	if err != nil {
		return WireSignature{}, [32]byte{}, err
	}
	connID := ConnectionID(req)
	digest, err := PhantomAgentDigest(req.Env, connID)
	if err != nil {
		return WireSignature{}, [32]byte{}, err
	}
	priv := secp256k1.PrivKeyFromBytes(keyBytes)
	compact := ecdsa.SignCompact(priv, digest[:], false)
	return WireSignature{
		R: "0x" + hex.EncodeToString(compact[1:33]),
		S: "0x" + hex.EncodeToString(compact[33:65]),
		V: int(compact[0]),
	}, digest, nil
}

func AddressFromPubKey(pub *secp256k1.PublicKey) string {
	uncompressed := pub.SerializeUncompressed()
	h := keccak256(uncompressed[1:])
	return "0x" + hex.EncodeToString(h[12:])
}
