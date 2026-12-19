package f1_pension_rebal_forward

const (
	StrategyName    = "F1_PENSION_MONTH_END_REBAL"
	TradingDaysYear = 252.0
	LookbackCalDays = 120
	IRXSymbol       = "^IRX"
	EquityGrossQtr  = 1.0
	EquityGrossNonQ = 0.80
)

var TradeSymbols = []string{"IEF", "IWM", "MDY", "QQQ", "SPY", "TLT"}
var EquityBasket = []string{"SPY", "QQQ", "IWM", "MDY"}
var BondBasket = []string{"TLT", "IEF"}

type Bar struct {
	Date     string  `json:"date"`
	Open     float64 `json:"open"`
	High     float64 `json:"high"`
	Low      float64 `json:"low"`
	Close    float64 `json:"close"`
	AdjClose float64 `json:"adj_close"`
	AdjOpen  float64 `json:"adj_open"`
	Volume   float64 `json:"volume"`
}

type RatePoint struct {
	Date   string  `json:"date"`
	IRXPct float64 `json:"irx_pct"`
}

type MarketSeries struct {
	Dates    []string
	Symbols  []string
	SymIndex map[string]int
	AdjOpen  [][]float64
	AdjClose [][]float64
	IRXPct   []float64
	RfDaily  []float64
}

type SignalState struct {
	LastBarDate      string             `json:"last_market_bar_date"`
	NextTradingDay   string             `json:"next_trading_day"`
	TDToMonthEnd     int                `json:"td_to_month_end"`
	TDFromMonthStart int                `json:"td_from_month_start"`
	ActiveWindow     bool               `json:"active_window"`
	Triggered        bool               `json:"triggered"`
	RebalMonth       int                `json:"rebal_month"`
	MTDSpread        float64            `json:"mtd_spread"`
	Sigma20d         float64            `json:"sigma_20d"`
	SignalZ          float64            `json:"signal_z"`
	TargetWeights    map[string]float64 `json:"target_weights"`
	GrossExposure    float64            `json:"gross_exposure"`
	CashWeight       float64            `json:"cash_weight"`
}

type BookState struct {
	Equity float64            `json:"equity"`
	Cash   float64            `json:"cash"`
	Shares map[string]float64 `json:"shares"`
}

type ForwardLedgerRow struct {
	Strategy             string             `json:"strategy"`
	AsOfDate             string             `json:"as_of_date"`
	LastMarketBarDate    string             `json:"last_market_bar_date"`
	GeneratedAtUTC       string             `json:"generated_at_utc"`
	ForwardPaperDay      int                `json:"forward_paper_day"`
	StepDays             int                `json:"step_days"`
	Equity4bp            float64            `json:"equity_4bp"`
	Equity10bp           float64            `json:"equity_10bp"`
	Equity20bp           float64            `json:"equity_20bp"`
	RfCumEquity          float64            `json:"rf_cum_equity"`
	SPYCumEquity         float64            `json:"spy_cum_equity"`
	TargetWeights        map[string]float64 `json:"target_weights"`
	GrossExposure        float64            `json:"gross_exposure"`
	CashWeight           float64            `json:"cash_weight"`
	ActiveWindow         bool               `json:"active_window"`
	Triggered            bool               `json:"triggered"`
	NextTradingDay       string             `json:"next_trading_day"`
	TDToMonthEnd         int                `json:"td_to_month_end"`
	TDFromMonthStart     int                `json:"td_from_month_start"`
	RebalMonth           int                `json:"rebal_month"`
	MTDSpread            float64            `json:"mtd_spread"`
	Sigma20d             float64            `json:"sigma_20d"`
	SignalZ              float64            `json:"signal_z"`
	Turnover             float64            `json:"turnover"`
	Turnover4bp          float64            `json:"turnover_4bp"`
	Turnover10bp         float64            `json:"turnover_10bp"`
	Turnover20bp         float64            `json:"turnover_20bp"`
	MaxConserveErr       float64            `json:"max_conserve_err"`
	Book4bp              BookState          `json:"book_4bp"`
	Book10bp             BookState          `json:"book_10bp"`
	Book20bp             BookState          `json:"book_20bp"`
	EngineSourceSHA256   map[string]string  `json:"engine_source_sha256"`
	CombinedSourceSHA256 string             `json:"combined_source_sha256"`
}
