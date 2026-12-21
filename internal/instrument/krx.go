package instrument

import (
	"errors"
	"math/big"
	"sort"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type Market uint8

const (
	MarketKRXKOSPI Market = iota + 1
	MarketKRXKOSDAQ
	MarketUS
	MarketKRXETF
)

type BarInterval uint8

const (
	Interval1D BarInterval = iota
	Interval1M
	Interval5M
	Interval15M
	Interval60M
)

type Session uint8

const (
	SessionRegular Session = iota
	SessionNXTPre
	SessionNXTAfter
)

func NXTPreOpenMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + 8*3600*1_000_000
}

func NXTPreCloseMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + (8*3600+50*60)*1_000_000
}

func NXTAfterOpenMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + (15*3600+30*60)*1_000_000
}

func NXTAfterCloseMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + 20*3600*1_000_000
}

func CheckKRXVITrigger(refPrice, curPrice fixed.Price, thresholdBps fixed.Bps) bool {
	if refPrice.Ticks() <= 0 || curPrice.Ticks() <= 0 || thresholdBps.Int64() <= 0 {
		return false
	}
	diff := curPrice.Ticks() - refPrice.Ticks()
	if diff < 0 {
		diff = -diff
	}
	moveBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, refPrice.Ticks())
	if err != nil {
		return true
	}
	return moveBps >= thresholdBps.Int64()
}

var (
	ErrMissingCosts  = errors.New("instrument: explicit cost schedule required")
	ErrInvalidCost   = errors.New("instrument: invalid or negative cost parameter")
	ErrZeroFriction  = errors.New("instrument: cost schedule must have positive fee or slippage bps")
	ErrInvalidMarket = errors.New("instrument: invalid market")
	ErrInvalidSymbol = errors.New("instrument: empty symbol")
)

func KRXTickSizeWon(priceWon int64, market Market, date timeline.Date) int64 {
	if priceWon <= 0 {
		return 1
	}
	if market == MarketKRXETF {
		etfCutover := timeline.MakeDate(2023, time.December, 11)
		if !date.Before(etfCutover) && priceWon < 2_000 {
			return 1
		}
		return 5
	}
	unifiedCutover := timeline.MakeDate(2023, time.January, 25)
	if !date.Before(unifiedCutover) {
		switch {
		case priceWon < 2_000:
			return 1
		case priceWon < 5_000:
			return 5
		case priceWon < 20_000:
			return 10
		case priceWon < 50_000:
			return 50
		case priceWon < 200_000:
			return 100
		case priceWon < 500_000:
			return 500
		default:
			return 1_000
		}
	}
	if market == MarketKRXKOSDAQ {
		switch {
		case priceWon < 1_000:
			return 1
		case priceWon < 5_000:
			return 5
		case priceWon < 10_000:
			return 10
		case priceWon < 50_000:
			return 50
		default:
			return 100
		}
	}
	switch {
	case priceWon < 1_000:
		return 1
	case priceWon < 5_000:
		return 5
	case priceWon < 10_000:
		return 10
	case priceWon < 50_000:
		return 50
	case priceWon < 100_000:
		return 100
	case priceWon < 500_000:
		return 500
	default:
		return 1_000
	}
}

func IsOnKRXTickGrid(price fixed.Price, market Market, date timeline.Date) bool {
	if price.Ticks() <= 0 {
		return false
	}
	if price.Ticks()%fixed.Scale != 0 {
		return false
	}
	won := price.Ticks() / fixed.Scale
	step := KRXTickSizeWon(won, market, date)
	return won%step == 0
}

func KRXPriceLimitBps(date timeline.Date) fixed.Bps {
	expansionDate := timeline.MakeDate(2015, time.June, 15)
	if date.Before(expansionDate) {
		return fixed.NewBps(1500)
	}
	return fixed.NewBps(3000)
}

func KRXSellTaxBps(market Market, date timeline.Date) fixed.Bps {
	if market == MarketUS || market == MarketKRXETF {
		return fixed.NewBps(0)
	}
	if date.Before(timeline.MakeDate(2019, time.June, 3)) {
		return fixed.NewBps(30)
	}
	switch y := date.Year(); {
	case y <= 2020:
		return fixed.NewBps(25)
	case y == 2021 || y == 2022:
		return fixed.NewBps(23)
	case y == 2023:
		return fixed.NewBps(20)
	case y == 2024:
		return fixed.NewBps(18)
	case y == 2025:
		return fixed.NewBps(15)
	default:
		return fixed.NewBps(20)
	}
}

func KRXTradeSellTaxBps(market Market, tradeDate timeline.Date) fixed.Bps {
	return KRXSellTaxBps(market, AddKRXTradingDays(tradeDate, 2))
}

func roundKRXTickHalfUp(numTicks, denomTicks *big.Int, step int64) (*big.Int, bool) {
	if step <= 0 {
		return nil, false
	}
	bigStep := big.NewInt(step)
	bStep := new(big.Int).Mul(denomTicks, bigStep)
	twoBStep := new(big.Int).Lsh(bStep, 1)
	twoA := new(big.Int).Lsh(numTicks, 1)
	twoA.Add(twoA, bStep)
	q := new(big.Int).Quo(twoA, twoBStep)
	q.Mul(q, bigStep)
	if !q.IsInt64() {
		return nil, false
	}
	return q, true
}

func KRXExRightsBasePrice(prevClose, issuePrice fixed.Price, num, den int64, market Market, exDate timeline.Date) (fixed.Price, bool) {
	if prevClose.Ticks() <= 0 || issuePrice.Ticks() < 0 || num <= 0 || den <= 0 {
		return fixed.Price{}, false
	}
	bigDen := big.NewInt(den)
	bigNum := big.NewInt(num)
	totalShares := new(big.Int).Add(bigDen, bigNum)
	denomTicks := new(big.Int).Mul(totalShares, big.NewInt(fixed.Scale))

	termPrev := new(big.Int).Mul(big.NewInt(prevClose.Ticks()), bigDen)
	termIssue := new(big.Int).Mul(big.NewInt(issuePrice.Ticks()), bigNum)
	numTicks := new(big.Int).Add(termPrev, termIssue)

	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Price{}, false
	}
	step := KRXTickSizeWon(floorWonBig.Int64(), market, exDate)
	roundedBig, ok := roundKRXTickHalfUp(numTicks, denomTicks, step)
	if !ok {
		return fixed.Price{}, false
	}
	roundedWon := roundedBig.Int64()
	if roundedWon < 1 {
		roundedWon = 1
	}
	step2 := KRXTickSizeWon(roundedWon, market, exDate)
	if step2 != step && roundedWon%step2 != 0 {
		roundedBig, ok = roundKRXTickHalfUp(numTicks, denomTicks, step2)
		if !ok {
			return fixed.Price{}, false
		}
		roundedWon = roundedBig.Int64()
		if roundedWon < 1 {
			roundedWon = 1
		}
	}
	basePrice, err := fixed.PriceFromInt(roundedWon)
	if err != nil {
		return fixed.Price{}, false
	}
	return basePrice, true
}

type CostSchedule struct {
	Explicit            bool
	Market              Market
	BuyFeeBps           fixed.Bps
	SellFeeBps          fixed.Bps
	SlippageBps         fixed.Bps
	NXTSlippageExtraBps fixed.Bps
	SellTaxOverride     *fixed.Bps
}

func isKRXMarket(m Market) bool {
	return m == MarketKRXKOSPI || m == MarketKRXKOSDAQ
}

func IsKRXExchangeMarket(m Market) bool {
	return m == MarketKRXKOSPI || m == MarketKRXKOSDAQ || m == MarketKRXETF
}

func (c CostSchedule) Validate() error {
	if !c.Explicit {
		return ErrMissingCosts
	}
	switch c.Market {
	case MarketKRXKOSPI, MarketKRXKOSDAQ, MarketUS, MarketKRXETF:
	default:
		return ErrInvalidMarket
	}
	if c.BuyFeeBps.Int64() < 0 || c.SellFeeBps.Int64() < 0 || c.SlippageBps.Int64() < 0 || c.NXTSlippageExtraBps.Int64() < 0 {
		return ErrInvalidCost
	}
	if c.BuyFeeBps.Int64() >= fixed.BpsDenom || c.SellFeeBps.Int64() >= fixed.BpsDenom || c.SlippageBps.Int64() >= fixed.BpsDenom || c.NXTSlippageExtraBps.Int64() >= fixed.BpsDenom {
		return ErrInvalidCost
	}
	totSlip, err := fixed.CheckedAdd(c.SlippageBps.Int64(), c.NXTSlippageExtraBps.Int64())
	if err != nil || totSlip >= fixed.BpsDenom {
		return ErrInvalidCost
	}
	var maxSellTax int64
	if c.SellTaxOverride != nil {
		if c.SellTaxOverride.Int64() < 0 || c.SellTaxOverride.Int64() >= fixed.BpsDenom {
			return ErrInvalidCost
		}
		if isKRXMarket(c.Market) && c.SellTaxOverride.Int64() <= 0 {
			return ErrInvalidCost
		}
		maxSellTax = c.SellTaxOverride.Int64()
	} else if isKRXMarket(c.Market) {
		maxSellTax = 30
	}
	totSellCost, err := fixed.CheckedAdd(c.SellFeeBps.Int64(), maxSellTax)
	if err != nil || totSellCost >= fixed.BpsDenom {
		return ErrInvalidCost
	}
	if c.BuyFeeBps.Int64() == 0 && c.SellFeeBps.Int64() == 0 && c.SlippageBps.Int64() == 0 {
		return ErrZeroFriction
	}
	return nil
}

func (c CostSchedule) SellTaxBpsForMarket(market Market, date timeline.Date) fixed.Bps {
	eff := market
	if eff == 0 {
		eff = c.Market
	}
	if isKRXMarket(eff) {
		if c.SellTaxOverride != nil && c.SellTaxOverride.Int64() > 0 {
			return *c.SellTaxOverride
		}
		return KRXSellTaxBps(eff, date)
	}
	if c.SellTaxOverride != nil {
		return *c.SellTaxOverride
	}
	if eff == MarketUS || eff == MarketKRXETF {
		return fixed.NewBps(0)
	}
	return KRXSellTaxBps(eff, date)
}

func (c CostSchedule) Scaled(multiplier int64) (CostSchedule, error) {
	if multiplier <= 0 {
		return CostSchedule{}, ErrInvalidCost
	}
	buy, err := fixed.CheckedMul(c.BuyFeeBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	sell, err := fixed.CheckedMul(c.SellFeeBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	slip, err := fixed.CheckedMul(c.SlippageBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	nxtSlip, err := fixed.CheckedMul(c.NXTSlippageExtraBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	out := c
	out.BuyFeeBps = fixed.NewBps(buy)
	out.SellFeeBps = fixed.NewBps(sell)
	out.SlippageBps = fixed.NewBps(slip)
	out.NXTSlippageExtraBps = fixed.NewBps(nxtSlip)
	if c.SellTaxOverride != nil {
		tax, err := fixed.CheckedMul(c.SellTaxOverride.Int64(), multiplier)
		if err != nil {
			return CostSchedule{}, err
		}
		scaledTax := fixed.NewBps(tax)
		out.SellTaxOverride = &scaledTax
	}
	return out, nil
}

func DefaultKRXSchedule(market Market) CostSchedule {
	return CostSchedule{
		Explicit:    true,
		Market:      market,
		BuyFeeBps:   fixed.NewBps(2),
		SellFeeBps:  fixed.NewBps(2),
		SlippageBps: fixed.NewBps(10),
	}
}

type krxSubRule uint8

const (
	krxSubNone krxSubRule = iota
	krxSubSunOrOverlap
	krxSubSatSunOrOverlap
)

type krxLunarAnchors struct {
	year         int
	seollalMonth time.Month
	seollalDay   int
	buddhaMonth  time.Month
	buddhaDay    int
	chuseokMonth time.Month
	chuseokDay   int
}

var krxLunarTable2015To2030 = [16]krxLunarAnchors{
	{2015, time.February, 19, time.May, 25, time.September, 27},
	{2016, time.February, 8, time.May, 14, time.September, 15},
	{2017, time.January, 28, time.May, 3, time.October, 4},
	{2018, time.February, 16, time.May, 22, time.September, 24},
	{2019, time.February, 5, time.May, 12, time.September, 13},
	{2020, time.January, 25, time.April, 30, time.October, 1},
	{2021, time.February, 12, time.May, 19, time.September, 21},
	{2022, time.February, 1, time.May, 8, time.September, 10},
	{2023, time.January, 22, time.May, 27, time.September, 29},
	{2024, time.February, 10, time.May, 15, time.September, 17},
	{2025, time.January, 29, time.May, 5, time.October, 6},
	{2026, time.February, 17, time.May, 24, time.September, 25},
	{2027, time.February, 7, time.May, 13, time.September, 15},
	{2028, time.January, 27, time.May, 2, time.October, 3},
	{2029, time.February, 13, time.May, 20, time.September, 22},
	{2030, time.February, 3, time.May, 9, time.September, 12},
}

var krxSpecialClosures2015To2030 = [19]int{
	20150814,
	20160413,
	20160506,
	20170509,
	20171002,
	20180613,
	20200415,
	20200817,
	20220309,
	20220601,
	20231002,
	20240410,
	20241001,
	20250127,
	20250603,
	20260603,
	20280412,
	20300327,
	20300612,
}

var krxClosures2015To2030 = buildKRXClosures2015To2030()

func buildKRXClosures2015To2030() map[int]bool {
	closures := make(map[int]bool, 2048)
	for _, anchor := range krxLunarTable2015To2030 {
		y := anchor.year
		for cur := timeline.MakeDate(y, time.January, 1); cur.Year() == y; cur = cur.AddDays(1) {
			wd := cur.Weekday()
			if wd == time.Saturday || wd == time.Sunday {
				closures[cur.Int()] = true
			}
		}

		byDate := make(map[int][]krxSubRule, 24)
		addHoliday := func(d timeline.Date, rule krxSubRule) {
			k := d.Int()
			byDate[k] = append(byDate[k], rule)
		}

		addHoliday(timeline.MakeDate(y, time.January, 1), krxSubNone)
		samilRule := krxSubNone
		if y >= 2022 {
			samilRule = krxSubSatSunOrOverlap
		}
		addHoliday(timeline.MakeDate(y, time.March, 1), samilRule)
		addHoliday(timeline.MakeDate(y, time.May, 5), krxSubSatSunOrOverlap)
		addHoliday(timeline.MakeDate(y, time.June, 6), krxSubNone)
		if y >= 2026 {
			addHoliday(timeline.MakeDate(y, time.July, 17), krxSubSatSunOrOverlap)
		}

		post2021AugRule := krxSubNone
		if y >= 2021 {
			post2021AugRule = krxSubSatSunOrOverlap
		}
		addHoliday(timeline.MakeDate(y, time.August, 15), post2021AugRule)
		addHoliday(timeline.MakeDate(y, time.October, 3), post2021AugRule)
		addHoliday(timeline.MakeDate(y, time.October, 9), post2021AugRule)

		post2023MayRule := krxSubNone
		if y >= 2023 {
			post2023MayRule = krxSubSatSunOrOverlap
		}
		addHoliday(timeline.MakeDate(y, time.December, 25), post2023MayRule)

		seollal := timeline.MakeDate(y, anchor.seollalMonth, anchor.seollalDay)
		addHoliday(seollal.AddDays(-1), krxSubSunOrOverlap)
		addHoliday(seollal, krxSubSunOrOverlap)
		addHoliday(seollal.AddDays(1), krxSubSunOrOverlap)

		buddha := timeline.MakeDate(y, anchor.buddhaMonth, anchor.buddhaDay)
		addHoliday(buddha, post2023MayRule)

		chuseok := timeline.MakeDate(y, anchor.chuseokMonth, anchor.chuseokDay)
		addHoliday(chuseok.AddDays(-1), krxSubSunOrOverlap)
		addHoliday(chuseok, krxSubSunOrOverlap)
		addHoliday(chuseok.AddDays(1), krxSubSunOrOverlap)

		for _, sp := range krxSpecialClosures2015To2030 {
			if sp/10000 == y {
				sm := time.Month((sp / 100) % 100)
				sd := sp % 100
				addHoliday(timeline.MakeDate(y, sm, sd), krxSubNone)
			}
		}

		keys := make([]int, 0, len(byDate))
		yearPublicHoliday := make(map[int]bool, len(byDate)+8)
		for k := range byDate {
			keys = append(keys, k)
			yearPublicHoliday[k] = true
			closures[k] = true
		}
		sort.Ints(keys)

		var pendingSubs []timeline.Date
		for _, k := range keys {
			rules := byDate[k]
			d := timeline.MakeDate(k/10000, time.Month((k/100)%100), k%100)
			wd := d.Weekday()
			subCount := 0
			switch wd {
			case time.Sunday:
				for _, r := range rules {
					if r != krxSubNone {
						subCount++
					}
				}
			case time.Saturday:
				for _, r := range rules {
					if r == krxSubSatSunOrOverlap || (len(rules) > 1 && r == krxSubSunOrOverlap) {
						subCount++
					}
				}
			default:
				if len(rules) > 1 {
					elig := 0
					for _, r := range rules {
						if r != krxSubNone {
							elig++
						}
					}
					subCount = min(len(rules)-1, elig)
				}
			}
			for i := 0; i < subCount; i++ {
				pendingSubs = append(pendingSubs, d)
			}
		}

		for _, d := range pendingSubs {
			cur := d.AddDays(1)
			for cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday || yearPublicHoliday[cur.Int()] {
				cur = cur.AddDays(1)
			}
			yearPublicHoliday[cur.Int()] = true
			closures[cur.Int()] = true
		}

		closures[timeline.MakeDate(y, time.May, 1).Int()] = true

		ye := timeline.MakeDate(y, time.December, 31)
		for closures[ye.Int()] {
			ye = ye.AddDays(-1)
		}
		closures[ye.Int()] = true
	}
	return closures
}

func IsKRXTradingDay(d timeline.Date) bool {
	if d.IsZero() {
		return false
	}
	y := d.Year()
	if y >= 2015 && y <= 2030 {
		return !krxClosures2015To2030[d.Int()]
	}
	return isKRXTradingDayFallback(d)
}

func isKRXTradingDayFallback(d timeline.Date) bool {
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	y := d.Year()
	m := d.Month()
	day := d.Day()
	switch m {
	case time.January:
		if day == 1 {
			return false
		}
	case time.March:
		if day == 1 {
			return false
		}
		if y >= 2022 && wd == time.Monday && (day == 2 || day == 3) {
			return false
		}
	case time.May:
		if day == 1 || day == 5 {
			return false
		}
		if y >= 2014 && wd == time.Monday && (day == 6 || day == 7) {
			return false
		}
	case time.June:
		if day == 6 {
			return false
		}
	case time.July:
		if y >= 2026 && (day == 17 || (wd == time.Monday && (day == 18 || day == 19))) {
			return false
		}
	case time.August:
		if day == 15 {
			return false
		}
		if y >= 2021 && wd == time.Monday && (day == 16 || day == 17) {
			return false
		}
	case time.October:
		if day == 3 {
			return false
		}
		if y >= 2021 && wd == time.Monday && (day == 4 || day == 5) {
			return false
		}
		if y <= 1990 || y >= 2013 {
			if day == 9 {
				return false
			}
			if y >= 2021 && wd == time.Monday && (day == 10 || day == 11) {
				return false
			}
		}
	case time.December:
		if day == 25 {
			return false
		}
		if y >= 2023 && wd == time.Monday && (day == 26 || day == 27) {
			return false
		}
		if day == 31 || ((day == 29 || day == 30) && wd == time.Friday) {
			return false
		}
	}
	return true
}

func AddKRXTradingDays(d timeline.Date, n int) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	step := 1
	rem := n
	if n < 0 {
		step = -1
		rem = -n
	}
	for rem > 0 {
		cur = cur.AddDays(step)
		if IsKRXTradingDay(cur) {
			rem--
		}
	}
	return cur
}

func PrevOrSameKRXTradingDay(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	for !IsKRXTradingDay(cur) {
		cur = cur.AddDays(-1)
	}
	return cur
}

func NextOrSameKRXTradingDay(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	for !IsKRXTradingDay(cur) {
		cur = cur.AddDays(1)
	}
	return cur
}

func KRXExRightsDate(recordDate timeline.Date) timeline.Date {
	if recordDate.IsZero() {
		return timeline.Date{}
	}
	return AddKRXTradingDays(PrevOrSameKRXTradingDay(recordDate), -1)
}

func easterSundayDate(year int) timeline.Date {
	a := year % 19
	b := year / 100
	c := year % 100
	d := b / 4
	e := b % 4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i := c / 4
	k := c % 4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	day := ((h + l - 7*m + 114) % 31) + 1
	return timeline.MakeDate(year, time.Month(month), day)
}

func isObservedFixedWeekday(day int, wd time.Weekday, targetDay int) bool {
	return day == targetDay ||
		(day == targetDay-1 && wd == time.Friday) ||
		(day == targetDay+1 && wd == time.Monday)
}

func IsNYSETradingDay(d timeline.Date) bool {
	if d.IsZero() {
		return false
	}
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	switch d.Int() {
	case 20121029, 20121030, 20181205, 20250109:
		return false
	}
	y := d.Year()
	m := d.Month()
	day := d.Day()
	switch m {
	case time.January:
		if day == 1 || (day == 2 && wd == time.Monday) {
			return false
		}
		if y >= 1998 && wd == time.Monday && day >= 15 && day <= 21 {
			return false
		}
	case time.February:
		if wd == time.Monday && day >= 15 && day <= 21 {
			return false
		}
	case time.March, time.April:
		if d == easterSundayDate(y).AddDays(-2) {
			return false
		}
	case time.May:
		if wd == time.Monday && day >= 25 && day <= 31 {
			return false
		}
	case time.June:
		if y >= 2022 && isObservedFixedWeekday(day, wd, 19) {
			return false
		}
	case time.July:
		if isObservedFixedWeekday(day, wd, 4) {
			return false
		}
	case time.September:
		if wd == time.Monday && day >= 1 && day <= 7 {
			return false
		}
	case time.November:
		if wd == time.Thursday && day >= 22 && day <= 28 {
			return false
		}
	case time.December:
		if isObservedFixedWeekday(day, wd, 25) {
			return false
		}
	}
	return true
}

func AddNYSETradingDays(d timeline.Date, n int) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	step := 1
	rem := n
	if n < 0 {
		step = -1
		rem = -n
	}
	for rem > 0 {
		cur = cur.AddDays(step)
		if IsNYSETradingDay(cur) {
			rem--
		}
	}
	return cur
}
