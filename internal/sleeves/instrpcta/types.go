package instrpcta

import regimedetector "parangsae/internal/sleeves/regimedetector"

var (
	RPSymbols     = []string{"SPY", "IEF", "TLT", "GLD", "DBC"}
	CTASymbols    = []string{"SPY", "QQQ", "TLT", "IEF", "GLD", "DBC", "EFA", "EEM"}
	SectorSymbols = []string{"XLK", "XLF", "XLE", "XLV", "XLI", "XLP", "XLU", "XLY", "XLB"}
	AllETFSymbols = []string{
		"SPY", "QQQ", "TLT", "IEF", "GLD", "DBC", "EFA", "EEM",
		"XLK", "XLF", "XLE", "XLV", "XLI", "XLP", "XLU", "XLY", "XLB",
	}
	LiveYahooUniverse = []string{
		"SPY", "QQQ", "TLT", "IEF", "GLD", "DBC", "EFA", "EEM",
		"XLK", "XLF", "XLE", "XLV", "XLI", "XLP", "XLU", "XLY", "XLB",
		"^VIX", "^VIX3M", "BTC-USD", "ETH-USD",
	}
	FundingSymbols = []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"}
)

type EngineConfig struct {
	DevStartDate        string
	DevEndDate          string
	TargetVol           float64
	GrossCap            float64
	SingleETFCap        float64
	SleeveWeightMin     float64
	SleeveWeightMax     float64
	SleeveVolSpan       int
	ERCCovWindow        int
	ERCNoTradeBand      float64
	InflationCorrThresh float64
	CTAVolWindow        int
	CTADecayWindow      int
	CTAAtrWindow        int
	CTAStopATRMult      float64
	MDILookback         int
	SMTMinWindow        int
	SMTMaxWindow        int
	SMTPhi              float64
	SMTThreshold        float64
	SARTriggerDD        float64
	SARRecoveryPct      float64
	SARThrottleScale    float64
	BootstrapPaths      int
	BootstrapBlockLen   int
	BootstrapSeed       int64
	CarrySpreadGatePct  float64
	ForwardCostBpsRT    float64
}

func DefaultEngineConfig() EngineConfig {
	return EngineConfig{
		DevStartDate:        "2015-01-02",
		DevEndDate:          "2024-12-31",
		TargetVol:           0.08,
		GrossCap:            1.00,
		SingleETFCap:        0.35,
		SleeveWeightMin:     0.15,
		SleeveWeightMax:     0.50,
		SleeveVolSpan:       60,
		ERCCovWindow:        120,
		ERCNoTradeBand:      0.02,
		InflationCorrThresh: 0.20,
		CTAVolWindow:        60,
		CTADecayWindow:      20,
		CTAAtrWindow:        20,
		CTAStopATRMult:      2.5,
		MDILookback:         100,
		SMTMinWindow:        30,
		SMTMaxWindow:        120,
		SMTPhi:              0.5,
		SMTThreshold:        2.0,
		SARTriggerDD:        -0.08,
		SARRecoveryPct:      0.03,
		SARThrottleScale:    0.50,
		BootstrapPaths:      1000,
		BootstrapBlockLen:   20,
		BootstrapSeed:       20261219,
		CarrySpreadGatePct:  4.0,
		ForwardCostBpsRT:    20.0,
	}
}

type Bar struct {
	Date     string  `json:"date"`
	Open     float64 `json:"open"`
	High     float64 `json:"high"`
	Low      float64 `json:"low"`
	Close    float64 `json:"close"`
	AdjClose float64 `json:"adj_close"`
	AdjOpen  float64 `json:"adj_open"`
	AdjHigh  float64 `json:"adj_high"`
	AdjLow   float64 `json:"adj_low"`
	Volume   float64 `json:"volume"`
}

type RatePoint struct {
	Date       string  `json:"date"`
	RateAnnual float64 `json:"rate_annual"`
}

type AlignedMarket struct {
	Dates      []string
	Bars       map[string][]Bar
	SimpleRet  map[string][]float64
	RfAnnual   []float64
	RegimeData regimedetector.MarketData
}

type DevFenceAudit struct {
	FilesChecked int    `json:"files_checked"`
	TotalRows    int    `json:"total_rows"`
	HoldoutRows  int    `json:"holdout_rows"`
	MaxDateFound string `json:"max_date_found"`
}

type ERCSolution struct {
	Weights           []float64 `json:"weights"`
	RiskContributions []float64 `json:"risk_contributions"`
	TargetBudgets     []float64 `json:"target_budgets"`
	MaxRCErr          float64   `json:"max_rc_err"`
	PortfolioVol      float64   `json:"portfolio_vol"`
	Iterations        int       `json:"iterations"`
}

type StructuralBreakStats struct {
	SMT  float64 `json:"smt"`
	QADF float64 `json:"qadf"`
	CADF float64 `json:"cadf"`
	SADF float64 `json:"sadf"`
}

type BootstrapDDResult struct {
	Paths      int     `json:"paths"`
	BlockLen   int     `json:"block_len"`
	Seed       int64   `json:"seed"`
	MedianMDD  float64 `json:"median_mdd"`
	P90MDD     float64 `json:"p90_mdd"`
	P95MDD     float64 `json:"p95_mdd"`
	RealizedDD float64 `json:"realized_dd"`
}

type StopAndRestartState struct {
	LivePeak     float64 `json:"live_peak"`
	Throttled    bool    `json:"throttled"`
	ShadowTrough float64 `json:"shadow_trough"`
	TriggerCount int     `json:"trigger_count"`
	RestartCount int     `json:"restart_count"`
	ThrottledDay int     `json:"throttled_days"`
}

type StrategyMetrics struct {
	Name                   string             `json:"name"`
	CostBpsRT              float64            `json:"cost_bps_rt"`
	StartDate              string             `json:"start_date"`
	EndDate                string             `json:"end_date"`
	TradingDays            int                `json:"trading_days"`
	CAGR                   float64            `json:"cagr"`
	RfCAGR                 float64            `json:"rf_cagr"`
	ExRf                   float64            `json:"ex_rf"`
	AnnVol                 float64            `json:"ann_vol"`
	SharpeRf               float64            `json:"sharpe_rf"`
	MDD                    float64            `json:"mdd"`
	BootstrappedMDD50      float64            `json:"bootstrapped_mdd_50"`
	BootstrappedMDD90      float64            `json:"bootstrapped_mdd_90"`
	ExTop3DaysCAGR         float64            `json:"ex_top3_days_cagr"`
	NeweyWestT             float64            `json:"t_nw"`
	TurnoverPerYr          float64            `json:"turnover_per_yr"`
	AvgGross               float64            `json:"avg_gross"`
	MaxSingleETFGross      float64            `json:"max_single_etf_gross"`
	MaxConserveErr         float64            `json:"max_conserve_err"`
	ERCMaxRCErr            float64            `json:"erc_max_rc_err"`
	SARTriggerCount        int                `json:"sar_trigger_count"`
	SARRestartCount        int                `json:"sar_restart_count"`
	SARThrottledDays       int                `json:"sar_throttled_days"`
	AvgMDI100              float64            `json:"avg_mdi_100"`
	MaxSMT                 float64            `json:"max_smt"`
	SMTTriggerDays         int                `json:"smt_trigger_days"`
	YearlyReturns          map[string]float64 `json:"yearly_returns"`
	FinalEquity            float64            `json:"final_equity"`
}

type SimResult struct {
	Metrics       StrategyMetrics
	Dates         []string
	DailyReturns  []float64
	EquityCurve   []float64
	TargetWeights []map[string]float64
	FilledWeights []map[string]float64
}

type DevVerificationReport struct {
	GeneratedAtUTC      string                       `json:"generated_at_utc"`
	DevRange            string                       `json:"dev_range"`
	FenceAudit          DevFenceAudit                `json:"fence_audit"`
	EngineSourceSHA256  map[string]string            `json:"engine_source_sha256"`
	CombinedSourceHash  string                       `json:"combined_source_sha256"`
	Stress20Bps         map[string]StrategyMetrics   `json:"stress_20bps_rt"`
	Severe40Bps         map[string]StrategyMetrics   `json:"severe_40bps_rt"`
	StandaloneSleeves20 map[string]StrategyMetrics   `json:"standalone_sleeves_20bps_rt"`
	SleeveCorr3x3       map[string]map[string]float64 `json:"sleeve_corr_3x3"`
}

type CarrySymbolStatus struct {
	Symbol        string  `json:"symbol"`
	Funding7dAPR  float64 `json:"funding_7d_apr_pct"`
	Funding30dAPR float64 `json:"funding_30d_apr_pct"`
	BasisBps      float64 `json:"basis_bps"`
	MarkPrice     float64 `json:"mark_price"`
	IndexPrice    float64 `json:"index_price"`
}

type CarryOverlayReadout struct {
	CarryOverlayGate   bool                `json:"carry_overlay_gate"`
	Binance7dFunding   float64             `json:"binance_7d_funding_apr_pct"`
	Binance30dFunding  float64             `json:"binance_30d_funding_apr_pct"`
	RfPct              float64             `json:"rf_pct"`
	CarrySpreadAPRPct  float64             `json:"carry_spread_apr_pct"`
	LiveBasisBps       float64             `json:"live_basis_bps"`
	SpreadGateMinPct   float64             `json:"spread_gate_min_pct"`
	MixedIntoOptimizer bool                `json:"mixed_into_optimizer"`
	PerSymbol          []CarrySymbolStatus `json:"per_symbol"`
}

type SectorPick struct {
	Symbol       string  `json:"symbol"`
	Ret12_1M     float64 `json:"ret_12_1m"`
	Rf12_1M      float64 `json:"rf_12_1m"`
	Excess12_1M  float64 `json:"excess_12_1m"`
	Smoothness   float64 `json:"fip_smoothness"`
	Score        float64 `json:"score"`
	PassedRfGate bool    `json:"passed_rf_gate"`
	Weight       float64 `json:"weight"`
}

type LiveAllocationSnapshot struct {
	AsOfDate              string                     `json:"as_of_date"`
	LastMarketBarDate     string                     `json:"last_market_bar_date"`
	GeneratedAtUTC        string                     `json:"generated_at_utc"`
	Mode                  string                     `json:"mode"`
	ForwardPaperDay       int                        `json:"forward_paper_day"`
	ETFTargetWeights      map[string]float64         `json:"etf_target_weights"`
	ShadowTargetWeights   map[string]float64         `json:"shadow_target_weights"`
	GrossExposure         float64                    `json:"gross_exposure"`
	NetExposure           float64                    `json:"net_exposure"`
	TBillCashWeight       float64                    `json:"tbill_cash_weight"`
	TBillProxy            string                     `json:"tbill_proxy"`
	MaxSingleETFGross     float64                    `json:"max_single_etf_gross"`
	SleeveWeights         map[string]float64         `json:"sleeve_weights"`
	SleeveEWMAVols        map[string]float64         `json:"sleeve_ewma_vols"`
	RPERCWeights          map[string]float64         `json:"rp_erc_weights"`
	RPERCRiskContrib      map[string]float64         `json:"rp_erc_risk_contributions"`
	RPERCTargetBudgets    map[string]float64         `json:"rp_erc_target_budgets"`
	RPERCMaxRCErr         float64                    `json:"rp_erc_max_rc_err"`
	RPERCInflationShock   bool                       `json:"rp_erc_inflation_shock"`
	CTASymWeights         map[string]float64         `json:"cta_sym_weights"`
	CTASymSignals         map[string]float64         `json:"cta_sym_decayed_signals"`
	MDI100d               float64                    `json:"mdi_100d"`
	QMSectorWeights       map[string]float64         `json:"qm_sector_weights"`
	QMSectorPicks         []SectorPick               `json:"qm_sector_picks"`
	QMCashWeight          float64                    `json:"qm_cash_weight"`
	Regime                regimedetector.RegimePoint `json:"regime_4axis"`
	StructuralBreak       StructuralBreakStats       `json:"structural_break_spy"`
	RiskLensMultiplier    float64                    `json:"risk_lens_multiplier"`
	VolTargetScalar       float64                    `json:"vol_target_scalar"`
	ExAntePortfolioVol    float64                    `json:"ex_ante_portfolio_vol"`
	LiveEquity            float64                    `json:"live_equity"`
	ShadowEquity          float64                    `json:"shadow_equity"`
	StopAndRestartMult    float64                    `json:"stop_and_restart_multiplier"`
	SARState              StopAndRestartState        `json:"sar_state"`
	CarryOverlay          CarryOverlayReadout        `json:"carry_overlay"`
	EngineSourceSHA256    map[string]string          `json:"engine_source_sha256"`
	CombinedSourceSHA256  string                     `json:"combined_source_sha256"`
}
