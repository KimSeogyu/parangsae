package regimedetector

type VolRegime string

const (
	VolCalm     VolRegime = "VOL_CALM"
	VolElevated VolRegime = "VOL_ELEVATED"
	VolCrisis   VolRegime = "VOL_CRISIS"
)

type TrendRegime string

const (
	TrendUp   TrendRegime = "TREND_UP"
	TrendDown TrendRegime = "TREND_DOWN"
	ChopMR    TrendRegime = "CHOP_MR"
)

type CorrRegime string

const (
	CorrDiversified        CorrRegime = "DIVERSIFIED"
	CorrInflationShock     CorrRegime = "INFLATION_CORR_SHOCK"
	CorrRiskOffConvergence CorrRegime = "RISKOFF_CONVERGENCE"
)

type CarryRegime string

const (
	CarryRich        CarryRegime = "CARRY_RICH"
	CarryNeutral     CarryRegime = "CARRY_NEUTRAL"
	CarryCompressed  CarryRegime = "CARRY_COMPRESSED"
	CarryUnavailable CarryRegime = "CARRY_UNAVAILABLE"
)

type DailyBar struct {
	Date     string  `json:"date"`
	Open     float64 `json:"open"`
	High     float64 `json:"high"`
	Low      float64 `json:"low"`
	Close    float64 `json:"close"`
	AdjClose float64 `json:"adj_close"`
	Volume   float64 `json:"volume"`
}

type FundingPoint struct {
	Symbol    string  `json:"symbol"`
	TimeMS    int64   `json:"time_ms"`
	Date      string  `json:"date"`
	Rate      float64 `json:"rate"`
	MarkPrice float64 `json:"mark_price"`
}

type LiveBasisPoint struct {
	Symbol          string  `json:"symbol"`
	MarkPrice       float64 `json:"mark_price"`
	IndexPrice      float64 `json:"index_price"`
	LastFundingRate float64 `json:"last_funding_rate"`
	BasisBps        float64 `json:"basis_bps"`
	TimeMS          int64   `json:"time_ms"`
}

type MarketData struct {
	Bars      map[string][]DailyBar     `json:"bars"`
	Funding   map[string][]FundingPoint `json:"funding"`
	LiveBasis map[string]LiveBasisPoint `json:"live_basis,omitempty"`
}

type SleeveWeights struct {
	EquityTrend    float64 `json:"equity_trend"`
	BondDuration   float64 `json:"bond_duration"`
	GoldCommodity  float64 `json:"gold_commodity"`
	CryptoMomentum float64 `json:"crypto_momentum"`
	CryptoCarry    float64 `json:"crypto_carry"`
	CashDefensive  float64 `json:"cash_defensive"`
}

type RegimePoint struct {
	Date                 string        `json:"date"`
	VolState             VolRegime     `json:"vol_state"`
	RawVolState          VolRegime     `json:"raw_vol_state"`
	CrisisProb           float64       `json:"crisis_prob"`
	HamiltonHighVolProb  float64       `json:"hamilton_high_vol_prob"`
	RV20                 float64       `json:"rv_20d"`
	RV120                float64       `json:"rv_120d"`
	VolRatio             float64       `json:"vol_ratio"`
	VIX                  float64       `json:"vix"`
	VIX3M                float64       `json:"vix3m"`
	VIXTermSlope         float64       `json:"vix_term_slope"`
	TrendState           TrendRegime   `json:"trend_state"`
	RawTrendState        TrendRegime   `json:"raw_trend_state"`
	SPY_ER20             float64       `json:"spy_er_20d"`
	SPY_ER60             float64       `json:"spy_er_60d"`
	SPY_Ret20            float64       `json:"spy_ret_20d"`
	SPY_Ret60            float64       `json:"spy_ret_60d"`
	SPY_Ret120           float64       `json:"spy_ret_120d"`
	SPY_DD252            float64       `json:"spy_dd_252d"`
	BTC_ER20             float64       `json:"btc_er_20d"`
	BTC_DD252            float64       `json:"btc_dd_252d"`
	CorrState            CorrRegime    `json:"corr_state"`
	RawCorrState         CorrRegime    `json:"raw_corr_state"`
	CorrSPYTLT60         float64       `json:"corr_spy_tlt_60d"`
	CorrSPYBTC60         float64       `json:"corr_spy_btc_60d"`
	CarryState           CarryRegime   `json:"carry_state"`
	RawCarryState        CarryRegime   `json:"raw_carry_state"`
	CarryAvailable       bool          `json:"carry_available"`
	Funding7dAPRPct      float64       `json:"funding_7d_apr_pct"`
	Funding30dAPRPct     float64       `json:"funding_30d_apr_pct"`
	HasLiveBasis         bool          `json:"has_live_basis"`
	AvgBasisBps          float64       `json:"avg_basis_bps"`
	ActiveFundingSymbols int           `json:"active_funding_symbols"`
	RecommendedWeights   SleeveWeights `json:"recommended_weights"`
}

type Config struct {
	MinDwellDays              int
	HamiltonP00               float64
	HamiltonP11               float64
	HamiltonLowSigmaMult      float64
	HamiltonHighSigmaMult     float64
	HamiltonInitialDailySigma float64
	HamiltonSigmaFloor        float64
	HamiltonSigmaCeiling      float64
	HamiltonBaselineWindow    int
	RVShortWindow             int
	RVLongWindow              int
	ERShortWindow             int
	ERLongWindow              int
	DrawdownWindow            int
	CorrWindow                int
	InflationCorrThreshold    float64
	RiskOffBTCStockThreshold  float64
	CarryRichAPRPct           float64
	CarryNeutralFloorAPRPct   float64
	FundingSymbols            []string
}

type RegimeSignals struct {
	Vol        VolRegime
	Trend      TrendRegime
	Corr       CorrRegime
	Carry      CarryRegime
	CrisisProb float64
}

func DefaultConfig() Config {
	return Config{
		MinDwellDays:              3,
		HamiltonP00:               0.985,
		HamiltonP11:               0.940,
		HamiltonLowSigmaMult:      0.80,
		HamiltonHighSigmaMult:     2.40,
		HamiltonInitialDailySigma: 0.0085,
		HamiltonSigmaFloor:        0.0060,
		HamiltonSigmaCeiling:      0.0140,
		HamiltonBaselineWindow:    252,
		RVShortWindow:             20,
		RVLongWindow:              120,
		ERShortWindow:             20,
		ERLongWindow:              60,
		DrawdownWindow:            252,
		CorrWindow:                60,
		InflationCorrThreshold:    0.20,
		RiskOffBTCStockThreshold:  0.45,
		CarryRichAPRPct:           12.0,
		CarryNeutralFloorAPRPct:   5.0,
		FundingSymbols:            []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"},
	}
}
