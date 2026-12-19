package mft_mech_flow

const (
	MaxDevDate      = "2024-12-31"
	DevStartDate    = "2015-01-02"
	DevEndDate      = "2024-12-31"
	WarmupStartDate = "2014-01-02"
	TradingDaysYear = 252.0
)

var RequiredETFs = []string{
	"IEF", "IWM", "MDY", "QQQ", "SHY", "SPY", "TLT",
	"XBI", "XLB", "XLE", "XLF", "XLI", "XLK", "XLP", "XLU", "XLV", "XLY", "XRT",
}

var SectorETFs = []string{
	"XLB", "XLE", "XLF", "XLI", "XLK", "XLP", "XLU", "XLV", "XLY",
}

var SleeveNames = []string{
	"F1_PENSION_MONTH_END_REBAL",
	"F2_TURN_OF_MONTH_PAYCHECK",
	"F3_TREASURY_INDEX_EXTENSION",
	"F4_QUARTERLY_WINDOW_DRESSING_TAX",
	"F5A_FOMC_PRE_DRIFT",
	"F5B_OPEX_WEEK_FLOW",
}

var CombinerNames = []string{
	"FLOW_EQ_CROSS",
	"FLOW_IVP_VOLTARGET_CROSS",
	"FLOW_NONNEG_QP_CROSS",
	"FLOW_SEPARATE_NO_CROSS",
}

type CostTier struct {
	Name      string
	CostBpsRT float64
}

var DefaultCostTiers = []CostTier{
	{Name: "IBKR_4BP", CostBpsRT: 4.0},
	{Name: "HYBRID_10BP", CostBpsRT: 10.0},
	{Name: "STRESS_20BP", CostBpsRT: 20.0},
	{Name: "SEVERE_40BP", CostBpsRT: 40.0},
}

type FenceAudit struct {
	FilesChecked int    `json:"files_checked"`
	TotalRows    int    `json:"total_rows"`
	HoldoutRows  int    `json:"holdout_rows"`
	MaxDateFound string `json:"max_date_found"`
}

type MarketData struct {
	Dates       []string
	Symbols     []string
	SymIndex    map[string]int
	AdjOpen     [][]float64
	AdjClose    [][]float64
	VIXClose    []float64
	VIX3MClose  []float64
	RfDaily     []float64
	Calendar    CalendarInfo
	Fence       FenceAudit
	DevStartIdx int
	DevEndIdx   int
}

type CalendarInfo struct {
	Year             []int
	Month            []int
	TDFromMonthStart []int
	TDToMonthEnd     []int
	PrevMonthEndIdx  []int
	IsFOMC           []bool
	IsOpExActive     []bool
}

type FillSlot struct {
	Active  bool
	Weights []float64
}

type CausalFillQueue struct {
	OpenSlot  FillSlot
	CloseSlot FillSlot
}

type MultiSleeveSlot struct {
	Active        bool
	SleeveWeights [][]float64
}

type MultiSleeveFillQueue struct {
	OpenSlot  MultiSleeveSlot
	CloseSlot MultiSleeveSlot
}

type SimResult struct {
	Name           string
	CostBpsRT      float64
	DailyRet       []float64
	DailyTurnover  []float64
	DailyGross     []float64
	DailyActive    []bool
	HeldWeights    [][]float64
	CloseWeights   [][]float64
	DailyCostDrag  []float64
	MaxConserveErr float64
	MaxSingleGross float64
}

type StrategyMetrics struct {
	Name                string             `json:"name"`
	Kind                string             `json:"kind"`
	CostTier            string             `json:"cost_tier"`
	CostBpsRT           float64            `json:"cost_bps_rt"`
	StartDate           string             `json:"start_date"`
	EndDate             string             `json:"end_date"`
	TradingDays         int                `json:"trading_days"`
	CAGR                float64            `json:"cagr"`
	RfCAGR              float64            `json:"rf_cagr"`
	ExRf                float64            `json:"ex_rf"`
	AnnVol              float64            `json:"ann_vol"`
	SharpeRf            float64            `json:"sharpe_rf"`
	MDD                 float64            `json:"mdd"`
	BootMDD50           float64            `json:"bootstrapped_mdd_50"`
	BootMDD90           float64            `json:"bootstrapped_mdd_90"`
	ExTop3DaysCAGR      float64            `json:"ex_top3_days_cagr"`
	MarginBps           float64            `json:"margin_bps"`
	MarginBpsRT         float64            `json:"margin_bps_rt"`
	TurnoverPerYr       float64            `json:"turnover_per_yr"`
	ActiveDaysPct       float64            `json:"active_days_pct"`
	CrossingSavingsBps  float64            `json:"crossing_savings_bps_per_yr"`
	TNW                 float64            `json:"t_nw"`
	P7D                 float64            `json:"p_7d"`
	AvgGross            float64            `json:"avg_gross"`
	MaxSingleETFGross   float64            `json:"max_single_etf_gross"`
	MaxConserveErr      float64            `json:"max_conserve_err"`
	CorrVsSPY           float64            `json:"corr_vs_spy"`
	CorrVs6040          float64            `json:"corr_vs_60_40"`
	YearlyCorrInstRPCTA float64            `json:"yearly_corr_vs_inst_rp_cta"`
	YearlyReturns       map[string]float64 `json:"yearly_returns"`
	FinalEquity         float64            `json:"final_equity"`
}

type FullReport struct {
	GeneratedAtUTC       string                                `json:"generated_at_utc"`
	DevRange             string                                `json:"dev_range"`
	WarmupRange          string                                `json:"warmup_range"`
	FenceAudit           FenceAudit                            `json:"fence_audit"`
	EngineSourceSHA256   map[string]string                     `json:"engine_source_sha256"`
	CombinedSourceSHA256 string                                `json:"combined_source_sha256"`
	CostTiers            map[string]map[string]StrategyMetrics `json:"cost_tiers"`
	SleeveCorr6x6        map[string]map[string]float64         `json:"sleeve_corr_6x6_stress_20bp"`
	InstRPCTAYearly      map[string]float64                    `json:"inst_rp_cta_yearly_ref"`
	QPMaxKKTResidual     float64                               `json:"qp_max_kkt_residual"`
}
