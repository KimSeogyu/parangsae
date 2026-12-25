package hyperliquid

import (
	"bytes"
	"encoding/binary"
)

type OrderWire struct {
	Asset      uint32
	IsBuy      bool
	LimitPx    string
	Size       string
	ReduceOnly bool
	TIF        string
	Cloid      string
}

type CancelByCloidWire struct {
	Asset uint32
	Cloid string
}

type CancelByOIDWire struct {
	Asset uint32
	OID   uint64
}

func EncodeOrderAction(orders []OrderWire) []byte {
	var b bytes.Buffer
	writeMapHeader(&b, 3)
	writeString(&b, "type")
	writeString(&b, "order")
	writeString(&b, "orders")
	writeArrayHeader(&b, len(orders))
	for _, o := range orders {
		writeOneOrder(&b, o)
	}
	writeString(&b, "grouping")
	writeString(&b, "na")
	return b.Bytes()
}

func writeOneOrder(b *bytes.Buffer, o OrderWire) {
	n := 6
	if o.Cloid != "" {
		n = 7
	}
	writeMapHeader(b, n)
	writeString(b, "a")
	writeUint(b, uint64(o.Asset))
	writeString(b, "b")
	writeBool(b, o.IsBuy)
	writeString(b, "p")
	writeString(b, o.LimitPx)
	writeString(b, "s")
	writeString(b, o.Size)
	writeString(b, "r")
	writeBool(b, o.ReduceOnly)
	writeString(b, "t")
	writeMapHeader(b, 1)
	writeString(b, "limit")
	writeMapHeader(b, 1)
	writeString(b, "tif")
	writeString(b, o.TIF)
	if o.Cloid != "" {
		writeString(b, "c")
		writeString(b, o.Cloid)
	}
}

func EncodeCancelByCloidAction(cancels []CancelByCloidWire) []byte {
	var b bytes.Buffer
	writeMapHeader(&b, 2)
	writeString(&b, "type")
	writeString(&b, "cancelByCloid")
	writeString(&b, "cancels")
	writeArrayHeader(&b, len(cancels))
	for _, c := range cancels {
		writeMapHeader(&b, 2)
		writeString(&b, "asset")
		writeUint(&b, uint64(c.Asset))
		writeString(&b, "cloid")
		writeString(&b, c.Cloid)
	}
	return b.Bytes()
}

func EncodeCancelByOIDAction(cancels []CancelByOIDWire) []byte {
	var b bytes.Buffer
	writeMapHeader(&b, 2)
	writeString(&b, "type")
	writeString(&b, "cancel")
	writeString(&b, "cancels")
	writeArrayHeader(&b, len(cancels))
	for _, c := range cancels {
		writeMapHeader(&b, 2)
		writeString(&b, "a")
		writeUint(&b, uint64(c.Asset))
		writeString(&b, "o")
		writeUint(&b, c.OID)
	}
	return b.Bytes()
}

func EncodeScheduleCancelAction(deadlineMs uint64) []byte {
	var b bytes.Buffer
	writeMapHeader(&b, 2)
	writeString(&b, "type")
	writeString(&b, "scheduleCancel")
	writeString(&b, "time")
	writeUint(&b, deadlineMs)
	return b.Bytes()
}

func writeMapHeader(b *bytes.Buffer, n int) {
	if n <= 15 {
		b.WriteByte(0x80 | byte(n))
		return
	}
	b.WriteByte(0xde)
	_ = binary.Write(b, binary.BigEndian, uint16(n))
}

func writeArrayHeader(b *bytes.Buffer, n int) {
	if n <= 15 {
		b.WriteByte(0x90 | byte(n))
		return
	}
	if n <= 0xffff {
		b.WriteByte(0xdc)
		_ = binary.Write(b, binary.BigEndian, uint16(n))
		return
	}
	b.WriteByte(0xdd)
	_ = binary.Write(b, binary.BigEndian, uint32(n))
}

func writeString(b *bytes.Buffer, s string) {
	n := len(s)
	switch {
	case n <= 31:
		b.WriteByte(0xa0 | byte(n))
	case n <= 0xff:
		b.WriteByte(0xd9)
		b.WriteByte(byte(n))
	default:
		b.WriteByte(0xda)
		_ = binary.Write(b, binary.BigEndian, uint16(n))
	}
	b.WriteString(s)
}

func writeBool(b *bytes.Buffer, v bool) {
	if v {
		b.WriteByte(0xc3)
		return
	}
	b.WriteByte(0xc2)
}

func writeUint(b *bytes.Buffer, v uint64) {
	switch {
	case v <= 0x7f:
		b.WriteByte(byte(v))
	case v <= 0xff:
		b.WriteByte(0xcc)
		b.WriteByte(byte(v))
	case v <= 0xffff:
		b.WriteByte(0xcd)
		_ = binary.Write(b, binary.BigEndian, uint16(v))
	case v <= 0xffffffff:
		b.WriteByte(0xce)
		_ = binary.Write(b, binary.BigEndian, uint32(v))
	default:
		b.WriteByte(0xcf)
		_ = binary.Write(b, binary.BigEndian, v)
	}
}
