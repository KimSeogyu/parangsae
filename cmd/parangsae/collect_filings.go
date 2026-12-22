package main

import (
	"sort"
	"strings"

	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
)

func (cs *collectState) processDARTListItem(it opendart.ListItem) {
	sym := strings.TrimSpace(it.StockCode)
	if sym == "" || opendart.ValidateKRXSymbol(sym) != nil {
		return
	}
	if strings.TrimSpace(it.CorpCls) == "N" || strings.Contains(it.Rm, "넥") {
		return
	}
	if len(cs.explicitSyms) > 0 && !cs.explicitSymSet[sym] {
		return
	}
	it.StockCode = sym
	it.RceptNo = strings.TrimSpace(it.RceptNo)
	it.CorpCode = strings.TrimSpace(it.CorpCode)
	it.CorpName = strings.TrimSpace(it.CorpName)
	if mkt, ok := opendart.ResolveMarketFromFiling(it.CorpCls, it.Rm); ok {
		cs.filingMktBySym[sym] = mkt
	} else if strings.TrimSpace(it.CorpCls) == unlistedCorpCls {
		cs.unlistedFilers[sym] = true
	}
	if opendart.ValidateCorpCode(it.CorpCode) == nil {
		cs.corpCodeBySym[sym] = it.CorpCode
	}
	if it.CorpName != "" {
		cs.corpNameBySym[sym] = it.CorpName
	}
	if _, matched := matchEventDisclosureFamily(it.ReportNm); matched {
		cs.matchedFilings = append(cs.matchedFilings, it)
	}
}

func (cs *collectState) classifyDARTFilings(allItems []opendart.ListItem) {
	cs.filingMktBySym = make(map[string]instrument.Market)
	cs.unlistedFilers = make(map[string]bool)
	cs.corpCodeBySym = make(map[string]string)
	cs.corpNameBySym = make(map[string]string)
	for _, it := range allItems {
		cs.processDARTListItem(it)
	}
	if len(cs.explicitSyms) > 0 {
		cs.targetSyms = append([]string(nil), cs.explicitSyms...)
		return
	}
	seenSym := make(map[string]bool)
	for _, it := range cs.matchedFilings {
		if !seenSym[it.StockCode] {
			seenSym[it.StockCode] = true
			cs.targetSyms = append(cs.targetSyms, it.StockCode)
		}
	}
	sort.Strings(cs.targetSyms)
}
