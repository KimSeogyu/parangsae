package lftqvqm

import "encoding/json"

type Constituent struct {
	Symbol     string `json:"symbol"`
	Security   string `json:"security"`
	GICSSector string `json:"gics_sector"`
	CIK        string `json:"cik"`
}

type DailyBar struct {
	Date     string  `json:"date"`
	Open     float64 `json:"open"`
	High     float64 `json:"high"`
	Low      float64 `json:"low"`
	Close    float64 `json:"close"`
	AdjClose float64 `json:"adj_close"`
	Volume   float64 `json:"volume"`
}

type SplitEvent struct {
	Date        string  `json:"date"`
	Numerator   float64 `json:"numerator"`
	Denominator float64 `json:"denominator"`
}

type CompanyFacts struct {
	CIK        json.RawMessage                   `json:"cik"`
	EntityName string                            `json:"entityName"`
	Facts      map[string]map[string]ConceptData `json:"facts"`
}

type ConceptData struct {
	Label string                 `json:"label"`
	Units map[string][]FactEntry `json:"units"`
}

type FactEntry struct {
	Start string  `json:"start"`
	End   string  `json:"end"`
	Val   float64 `json:"val"`
	Accn  string  `json:"accn"`
	FY    int     `json:"fy"`
	FP    string  `json:"fp"`
	Form  string  `json:"form"`
	Filed string  `json:"filed"`
	Frame string  `json:"frame"`
}

type PITMetric struct {
	Value    float64 `json:"value"`
	Valid    bool    `json:"valid"`
	Tag      string  `json:"tag"`
	FlowMode string  `json:"flow_mode"`
	Start    string  `json:"start"`
	End      string  `json:"end"`
	Filed    string  `json:"filed"`
}

type PITFundamental struct {
	Symbol             string   `json:"symbol"`
	CIK                string   `json:"cik"`
	UsedPredecessorCIK bool     `json:"used_predecessor_cik"`
	GICSSector         string   `json:"gics_sector"`
	AsOfDate           string   `json:"as_of_date"`
	EBIT               float64  `json:"ebit"`
	EBITValid          bool     `json:"ebit_valid"`
	EBITTag            string   `json:"ebit_tag"`
	EBITFlowMode       string   `json:"ebit_flow_mode"`
	EBITPeriodEnd      string   `json:"ebit_period_end"`
	LongTermDebt       float64  `json:"long_term_debt"`
	LTIncludesCurrent  bool     `json:"lt_includes_current"`
	ShortTermDebt      float64  `json:"short_term_debt"`
	TotalDebt          float64  `json:"total_debt"`
	Cash               float64  `json:"cash"`
	CashValid          bool     `json:"cash_valid"`
	Shares             float64  `json:"shares"`
	SharesValid        bool     `json:"shares_valid"`
	SharesTag          string   `json:"shares_tag"`
	SharesEnd          string   `json:"shares_end"`
	SharesFiled        string   `json:"shares_filed"`
	SplitFactor        float64  `json:"split_factor,omitempty"`
	Assets             float64  `json:"assets"`
	AssetsValid        bool     `json:"assets_valid"`
	AssetsPeriodEnd    string   `json:"assets_period_end"`
	Liabilities        float64  `json:"liabilities"`
	LiabilitiesValid   bool     `json:"liabilities_valid"`
	Equity             float64  `json:"equity"`
	EquityValid        bool     `json:"equity_valid"`
	Revenue            float64  `json:"revenue"`
	RevenueValid       bool     `json:"revenue_valid"`
	GrossProfit        float64  `json:"gross_profit"`
	GrossProfitValid   bool     `json:"gross_profit_valid"`
	GrossProfitTag     string   `json:"gross_profit_tag"`
	GPAFallback        bool     `json:"gpa_fallback"`
	CFO                float64  `json:"cfo"`
	CFOValid           bool     `json:"cfo_valid"`
	CFOFlowMode        string   `json:"cfo_flow_mode"`
	LatestFilingDate   string   `json:"latest_filing_date"`
	LatestPeriodEnd    string   `json:"latest_period_end"`
	MissingRequired    []string `json:"missing_required,omitempty"`
}

type HoldingWeight struct {
	Symbol             string  `json:"symbol"`
	Security           string  `json:"security"`
	GICSSector         string  `json:"gics_sector"`
	CIK                string  `json:"cik"`
	UsedPredecessorCIK bool    `json:"used_predecessor_cik,omitempty"`
	SplitFactor        float64 `json:"split_factor,omitempty"`
	WeightIdio         float64 `json:"weight_idio"`
	WeightEW           float64 `json:"weight_ew"`
	IdioVol60d         float64 `json:"idio_vol_60d"`
	BetaSPY60d         float64 `json:"beta_spy_60d"`
	Close              float64 `json:"close"`
	ADV20              float64 `json:"adv20"`
	MarketCap          float64 `json:"market_cap"`
	EnterpriseValue    float64 `json:"enterprise_value"`
	EBIT               float64 `json:"ebit"`
	EBITYield          float64 `json:"ebit_yield"`
	GPA                float64 `json:"gpa"`
	GPAFallback        bool    `json:"gpa_fallback,omitempty"`
	CFOToAssets        float64 `json:"cfo_to_assets"`
	NegDebtToAssets    float64 `json:"neg_debt_to_assets"`
	QualityComposite   float64 `json:"quality_composite"`
	Ret12_1            float64 `json:"ret_12_1"`
	FIP                float64 `json:"fip"`
	InQV               bool    `json:"in_qv"`
	InQM               bool    `json:"in_qm"`
	FlowMode           string  `json:"flow_mode"`
	LatestFilingDate   string  `json:"latest_filing_date"`
	LatestPeriodEnd    string  `json:"latest_period_end"`
}

type AuditStats struct {
	UniverseCount           int            `json:"universe_count"`
	PricedOK                int            `json:"priced_ok"`
	SECOK                   int            `json:"sec_ok"`
	LiquidityOK             int            `json:"liquidity_ok"`
	NonFinREOK              int            `json:"non_fin_re_ok"`
	QVEligible              int            `json:"qv_eligible"`
	QMEligible              int            `json:"qm_eligible"`
	GPAFallbackCount        int            `json:"gpa_fallback_count"`
	PredecessorCIKFallbacks []string       `json:"predecessor_cik_fallbacks"`
	SplitAdjustedSymbols    []string       `json:"split_adjusted_symbols,omitempty"`
	OverlapCount            int            `json:"overlap_count"`
	SkippedReasons          map[string]int `json:"skipped_reasons"`
	FailedPriceSymbols      []string       `json:"failed_price_symbols,omitempty"`
	FailedSECSymbols        []string       `json:"failed_sec_symbols,omitempty"`
	SPYClose                float64        `json:"spy_close"`
	SPYSMA252               float64        `json:"spy_sma252"`
	SPYAboveSMA252          bool           `json:"spy_above_sma252"`
	RFAnnual                float64        `json:"rf_annual"`
	SECCacheHits            int            `json:"sec_cache_hits"`
	PriceCacheHits          int            `json:"price_cache_hits"`
}

type LiveAllocationSnapshot struct {
	AsOfDate             string             `json:"as_of_date"`
	LastMarketBarDate    string             `json:"last_market_bar_date"`
	GeneratedAtUTC       string             `json:"generated_at_utc"`
	Mode                 string             `json:"mode"`
	ModeExecuted         string             `json:"mode_executed"`
	ForwardPaperDay      int                `json:"forward_paper_day"`
	RebalancedToday      bool               `json:"rebalanced_today"`
	LastRebalanceDate    string             `json:"last_rebalance_date"`
	LastRebalanceMonth   string             `json:"last_rebalance_month"`
	EquityIdio10bp       float64            `json:"equity_idio_10bp"`
	EquityIdio20bp       float64            `json:"equity_idio_20bp"`
	EquityEW10bp         float64            `json:"equity_ew_10bp"`
	EquityEW20bp         float64            `json:"equity_ew_20bp"`
	EquitySMA12M20bp     float64            `json:"equity_sma12m_20bp"`
	SPYEquity            float64            `json:"spy_equity"`
	RFEquity             float64            `json:"rf_equity"`
	TurnoverIdio         float64            `json:"turnover_idio"`
	TurnoverEW           float64            `json:"turnover_ew"`
	TurnoverSMA12M       float64            `json:"turnover_sma12m"`
	MaxConserveErr       float64            `json:"max_conserve_err"`
	QV25Holdings         []HoldingWeight    `json:"qv25_holdings"`
	QM25Holdings         []HoldingWeight    `json:"qm25_holdings"`
	OverlapSymbols       []string           `json:"overlap_symbols"`
	IdioVolWeights       map[string]float64 `json:"idio_vol_weights"`
	EWWeights            map[string]float64 `json:"ew_weights"`
	SMA12MWeights        map[string]float64 `json:"sma12m_weights"`
	MaxWeightIdio        float64            `json:"max_weight_idio"`
	SumWeightsIdio       float64            `json:"sum_weights_idio"`
	SumWeightsEW         float64            `json:"sum_weights_ew"`
	SumWeightsSMA12M     float64            `json:"sum_weights_sma12m"`
	SPYAboveSMA252       bool               `json:"spy_above_sma252"`
	AuditStats           AuditStats         `json:"audit_stats"`
	EngineSourceSHA256   map[string]string  `json:"engine_source_sha256"`
	CombinedSourceSHA256 string             `json:"combined_source_sha256"`
}

type EngineConfig struct {
	OutDir                   string
	ModuleDir                string
	AsOfDate                 string
	ForceRebalance           bool
	SECMaxCacheAgeDays       int
	MinTradingDays           int
	MinADV20                 float64
	MaxSingleWeight          float64
	TopNPerSleeve            int
	QualityKeepPct           float64
	MomKeepPct               float64
	VolFloor                 float64
	VolCap                   float64
	MinPricedGate            int
	MinNonFinFundamentalGate int
}

func DefaultEngineConfig(outDir, moduleDir, asOfDate string) EngineConfig {
	return EngineConfig{
		OutDir:                   outDir,
		ModuleDir:                moduleDir,
		AsOfDate:                 asOfDate,
		ForceRebalance:           false,
		SECMaxCacheAgeDays:       7,
		MinTradingDays:           252,
		MinADV20:                 10_000_000.0,
		MaxSingleWeight:          0.06,
		TopNPerSleeve:            25,
		QualityKeepPct:           0.60,
		MomKeepPct:               0.20,
		VolFloor:                 0.10,
		VolCap:                   0.60,
		MinPricedGate:            350,
		MinNonFinFundamentalGate: 250,
	}
}
