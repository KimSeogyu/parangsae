package main

import "parangsae/internal/fixed"

func wp9Px(v int64) fixed.Price {
	p, err := fixed.PriceFromInt(v)
	if err != nil {
		panic(err)
	}
	return p
}
