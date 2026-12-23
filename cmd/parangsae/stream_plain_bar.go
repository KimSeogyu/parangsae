package main

import (
	"bytes"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type plainBarScanner struct {
	rest []byte
	odd  bool
}

func (p *plainBarScanner) skip(literal string) {
	if !p.odd && len(p.rest) >= len(literal) && string(p.rest[:len(literal)]) == literal {
		p.rest = p.rest[len(literal):]
		return
	}
	p.odd = true
}

func (p *plainBarScanner) text(key string) string {
	p.skip(key)
	p.skip(`"`)
	end := bytes.IndexByte(p.rest, '"')
	if p.odd || end < 0 {
		p.odd = true
		return ""
	}
	for _, c := range p.rest[:end] {
		if c < ' ' || c > '~' || c == '\\' {
			p.odd = true
			return ""
		}
	}
	value := string(p.rest[:end])
	p.rest = p.rest[end+1:]
	return value
}

func (p *plainBarScanner) micros(key string) timeline.UtcMicros {
	const maxDigits = 18
	p.skip(key)
	n := 0
	var v int64
	for n < len(p.rest) && p.rest[n] >= '0' && p.rest[n] <= '9' && n < maxDigits {
		v = v*10 + int64(p.rest[n]-'0')
		n++
	}
	if p.odd || n == 0 || p.rest[0] == '0' {
		p.odd = true
		return 0
	}
	p.rest = p.rest[n:]
	return timeline.UtcMicros(v)
}

func (p *plainBarScanner) flag(key string) bool {
	p.skip(key)
	if bytes.HasPrefix(p.rest, []byte("true")) {
		p.skip("true")
		return true
	}
	p.skip("false")
	return false
}

func (p *plainBarScanner) date(key string) timeline.Date {
	d, err := timeline.ParseDate(p.text(key))
	p.odd = p.odd || err != nil
	return d
}

func (p *plainBarScanner) ticks(key string) int64 {
	v, err := fixed.ParseDecimal(p.text(key))
	p.odd = p.odd || err != nil
	return v
}

func (p *plainBarScanner) price(key string) fixed.Price {
	v, err := fixed.NewPrice(p.ticks(key))
	p.odd = p.odd || err != nil
	return v
}

func (p *plainBarScanner) qty(key string) fixed.Qty {
	v, err := fixed.NewQty(p.ticks(key))
	p.odd = p.odd || err != nil
	return v
}

func decodePlainBarLine(line []byte) (StreamRecord, bool) {
	p := plainBarScanner{rest: line}
	rec := StreamRecord{
		Kind:        "bar",
		Date:        p.date(`{"kind":"bar","date":`),
		EventTs:     timeline.NewEventTs(p.micros(`,"event_ts":`)),
		AvailableTs: timeline.NewAvailableTs(p.micros(`,"available_ts":`)),
		ReceivedTs:  timeline.NewReceivedTs(p.micros(`,"received_ts":`)),
		Symbol:      p.text(`,"symbol":`),
		Market:      p.text(`,"market":`),
		Bar: &StreamBar{
			RawOpen:     p.price(`,"bar":{"raw_open":`),
			RawHigh:     p.price(`,"raw_high":`),
			RawLow:      p.price(`,"raw_low":`),
			RawClose:    p.price(`,"raw_close":`),
			PrevClose:   p.price(`,"prev_close":`),
			Volume:      p.qty(`,"volume":`),
			IsHalted:    p.flag(`,"is_halted":`),
			IsDelisted:  p.flag(`,"is_delisted":`),
			VerifiedRaw: p.flag(`,"verified_raw":`),
		},
	}
	p.skip("}}")
	return rec, !p.odd && len(p.rest) == 0
}
