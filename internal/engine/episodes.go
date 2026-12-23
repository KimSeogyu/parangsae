package engine

import (
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (rs *runState) reparentEpisodeTree(childSym, targetParentSym string) error {
	if childSym == "" || targetParentSym == "" {
		return nil
	}
	cRoot := rootSym(rs.parentSym, childSym)
	pRoot := rootSym(rs.parentSym, targetParentSym)
	if cRoot == pRoot {
		return nil
	}
	rs.parentSym[cRoot] = pRoot
	addChildSym(rs.childrenByRoot, pRoot, cRoot)
	for _, desc := range rs.childrenByRoot[cRoot] {
		rs.parentSym[desc] = pRoot
		addChildSym(rs.childrenByRoot, pRoot, desc)
	}
	delete(rs.childrenByRoot, cRoot)
	return rs.mergeEpisodeIntoParent(cRoot, pRoot)
}

func (rs *runState) mergeEpisodeIntoParent(cRoot, pRoot string) error {
	epChild := rs.activeEpisodes[cRoot]
	if epChild == nil {
		return nil
	}
	epParent := rs.activeEpisodes[pRoot]
	if epParent == nil {
		epChild.symbol = pRoot
		rs.activeEpisodes[pRoot] = epChild
		delete(rs.activeEpisodes, cRoot)
		return nil
	}
	var err error
	epParent.netPnLTicks, err = fixed.CheckedAdd(epParent.netPnLTicks, epChild.netPnLTicks)
	if err != nil {
		return err
	}
	epParent.entryCostTicks, err = fixed.CheckedAdd(epParent.entryCostTicks, epChild.entryCostTicks)
	if err != nil {
		return err
	}
	if !epChild.entryDate.IsZero() && (epParent.entryDate.IsZero() || epChild.entryDate.Before(epParent.entryDate)) {
		epParent.entryDate = epChild.entryDate
	}
	if epChild.exitDate.After(epParent.exitDate) {
		epParent.exitDate = epChild.exitDate
	}
	delete(rs.activeEpisodes, cRoot)
	return nil
}

func (rs *runState) addEpisodePnL(sym string, delta int64) error {
	r := rootSym(rs.parentSym, sym)
	ep := rs.activeEpisodes[r]
	if ep == nil {
		return nil
	}
	next, err := fixed.CheckedAdd(ep.netPnLTicks, delta)
	if err != nil {
		return err
	}
	ep.netPnLTicks = next
	return nil
}

type fillEpisodeUpdate struct {
	symbol     string
	date       timeline.Date
	isBuy      bool
	opensShort bool
	notional   fixed.Notional
	fee        fixed.Notional
	tax        fixed.Notional
}

func (rs *runState) recordFillEpisode(u fillEpisodeUpdate) error {
	totalCost, err := fixed.CheckedAdd(u.fee.Ticks(), u.tax.Ticks())
	if err != nil {
		return err
	}
	r := rootSym(rs.parentSym, u.symbol)
	if u.isBuy {
		return rs.recordBuyEpisode(r, u.date, u.notional.Ticks(), totalCost)
	}
	return rs.recordSellEpisode(r, u, totalCost)
}

func (rs *runState) recordBuyEpisode(r string, date timeline.Date, notionalTicks, totalCost int64) error {
	ep := rs.activeEpisodes[r]
	if ep == nil {
		ep = &symbolEpisode{symbol: r, entryDate: date}
		rs.activeEpisodes[r] = ep
	}
	outflow, err := fixed.CheckedAdd(notionalTicks, totalCost)
	if err != nil {
		return err
	}
	ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
	if err != nil {
		return err
	}
	ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
	return err
}

func (rs *runState) recordSellEpisode(r string, u fillEpisodeUpdate, totalCost int64) error {
	ep := rs.activeEpisodes[r]
	if ep == nil && u.opensShort {
		ep = &symbolEpisode{symbol: r, entryDate: u.date}
		rs.activeEpisodes[r] = ep
	}
	if ep == nil {
		return nil
	}
	netProceeds, err := fixed.CheckedSub(u.notional.Ticks(), totalCost)
	if err != nil {
		return err
	}
	if u.opensShort {
		ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, u.notional.Ticks())
		if err != nil {
			return err
		}
	}
	ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, netProceeds)
	if err != nil {
		return err
	}
	ep.exitDate = u.date
	return nil
}

func (rs *runState) closeFlatEpisodes(ctxDate timeline.Date) error {
	if len(rs.activeEpisodes) == 0 {
		return nil
	}
	var closedRoots []string
	for r := range rs.activeEpisodes {
		if episodeTotalQtyTicks(rs.led, r, rs.childrenByRoot[r]) == 0 {
			closedRoots = append(closedRoots, r)
		}
	}
	if len(closedRoots) == 0 {
		return nil
	}
	sort.Strings(closedRoots)
	for _, r := range closedRoots {
		ep := rs.activeEpisodes[r]
		entryCost, err := fixed.NewNotional(ep.entryCostTicks)
		if err != nil {
			return err
		}
		rs.res.TradePnLs = append(withRoom(rs, rs.res.TradePnLs), TradePnL{
			EntryDate: ep.entryDate,
			ExitDate:  ctxDate,
			Symbol:    r,
			NetPnL:    fixed.NewCash(ep.netPnLTicks),
			EntryCost: entryCost,
			Closed:    true,
		})
		delete(rs.activeEpisodes, r)
		for _, ch := range rs.childrenByRoot[r] {
			delete(rs.parentSym, ch)
		}
		delete(rs.parentSym, r)
		delete(rs.childrenByRoot, r)
	}
	return nil
}

func (rs *runState) finalizeOpenEpisodes() error {
	if len(rs.activeEpisodes) == 0 {
		return nil
	}
	openRoots := make([]string, 0, len(rs.activeEpisodes))
	for r := range rs.activeEpisodes {
		openRoots = append(openRoots, r)
	}
	sort.Strings(openRoots)
	for _, r := range openRoots {
		ep := rs.activeEpisodes[r]
		mtmTicks, err := episodeMTMTicks(rs.led, rs.res.Marks, r, rs.childrenByRoot[r])
		if err != nil {
			return err
		}
		netTicks, err := fixed.CheckedAdd(ep.netPnLTicks, mtmTicks)
		if err != nil {
			return err
		}
		entryCost, err := fixed.NewNotional(ep.entryCostTicks)
		if err != nil {
			return err
		}
		rs.res.TradePnLs = append(withRoom(rs, rs.res.TradePnLs), TradePnL{
			EntryDate: ep.entryDate,
			ExitDate:  rs.lastCtxDate,
			Symbol:    r,
			NetPnL:    fixed.NewCash(netTicks),
			EntryCost: entryCost,
			Closed:    false,
		})
	}
	return nil
}
