package report

import "html/template"

var tmplFuncs = template.FuncMap{
	"mulf": func(a, b float64) float64 { return a * b },
}

var tearsheetTmpl = template.Must(template.New("tearsheet").Funcs(tmplFuncs).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.StrategyName}} — parangsae Tearsheet</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; margin: 0; padding: 24px; background: #f1f5f9; color: #0f172a; line-height: 1.5; }
  .wrap { max-width: 1120px; margin: 0 auto; }
  .card { background: #ffffff; border: 1px solid #e2e8f0; border-radius: 10px; padding: 20px; margin-bottom: 18px; box-shadow: 0 1px 2px rgba(15,23,42,0.04); }
  .header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: flex-start; gap: 16px; }
  h1 { margin: 0 0 6px; font-size: 22px; }
  h2 { margin: 0 0 12px; font-size: 16px; color: #1e293b; border-bottom: 1px solid #e2e8f0; padding-bottom: 6px; }
  .meta { font-size: 13px; color: #475569; }
  .badge { display: inline-block; padding: 4px 12px; border-radius: 999px; font-weight: 700; font-size: 13px; }
  .badge-pass { background: #dcfce7; color: #166534; }
  .badge-warn { background: #fef3c7; color: #92400e; }
  .badge-fail { background: #fee2e2; color: #991b1b; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 12px; }
  .kpi { background: #f8fafc; border: 1px solid #e2e8f0; border-radius: 8px; padding: 10px 12px; }
  .kpi-label { font-size: 11px; text-transform: uppercase; color: #64748b; letter-spacing: 0.04em; }
  .kpi-val { font-size: 17px; font-weight: 700; margin-top: 2px; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { padding: 7px 8px; border-bottom: 1px solid #e2e8f0; text-align: right; }
  th:first-child, td:first-child { text-align: left; }
  th { color: #475569; font-weight: 600; background: #f8fafc; }
  .prop { border: 1px solid #e2e8f0; border-radius: 8px; padding: 10px 14px; margin-bottom: 8px; }
  .prop-head { display: flex; justify-content: space-between; align-items: center; font-weight: 600; font-size: 14px; }
  .prop-sum { font-size: 13px; color: #334155; margin-top: 4px; }
  .prop-ce { font-size: 12px; color: #991b1b; background: #fef2f2; padding: 6px 8px; border-radius: 4px; margin-top: 6px; font-family: ui-monospace, monospace; }
  .heatmap td { text-align: center; font-size: 12px; border: 1px solid #ffffff; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card header">
    <div>
      <h1>{{.StrategyName}}</h1>
      <div class="meta">Hypothesis: <strong>{{.HypothesisID}}</strong> &middot; Track: {{.TrackLabel}} &middot; Window: {{.DateRange}}</div>
      <div class="meta">Trials M={{.TrialsM}} &middot; Prereg: <code title="{{.PreregFull}}">{{.PreregShort}}</code> &middot; Code: <code title="{{.CodeFull}}">{{.CodeShort}}</code></div>
    </div>
    <div><span class="badge {{.StatusClass}}">{{.Status}}</span></div>
  </div>

  <div class="card">
    <h2>Key Metrics</h2>
    <div class="grid">
      <div class="kpi"><div class="kpi-label">Initial Cash</div><div class="kpi-val">{{.Metrics.InitialCash}}</div></div>
      <div class="kpi"><div class="kpi-label">Final Equity</div><div class="kpi-val">{{.Metrics.FinalEquity}}</div></div>
      <div class="kpi"><div class="kpi-label">Net Return</div><div class="kpi-val">{{.Metrics.NetReturnPct}}</div></div>
      <div class="kpi"><div class="kpi-label">Net Excess vs Rf</div><div class="kpi-val">{{.Metrics.NetExcess}}</div></div>
      <div class="kpi"><div class="kpi-label">CAGR</div><div class="kpi-val">{{.Metrics.CAGR}}</div></div>
      <div class="kpi"><div class="kpi-label">Annual Volatility</div><div class="kpi-val">{{.Metrics.AnnualVol}}</div></div>
      <div class="kpi"><div class="kpi-label">Raw Sharpe</div><div class="kpi-val">{{.Metrics.RawSharpe}}</div></div>
      <div class="kpi"><div class="kpi-label">Excess Sharpe</div><div class="kpi-val">{{.Metrics.ExcessSharpe}}</div></div>
      <div class="kpi"><div class="kpi-label">DSR (M={{.TrialsM}})</div><div class="kpi-val">{{.Metrics.DSR}}</div></div>
      <div class="kpi"><div class="kpi-label">Max Drawdown</div><div class="kpi-val">{{.Metrics.MaxDrawdown}}</div></div>
      <div class="kpi"><div class="kpi-label">Trades (Win Rate)</div><div class="kpi-val">{{.Metrics.TotalTrades}} ({{.Metrics.WinRate}})</div></div>
      <div class="kpi"><div class="kpi-label">PnL HHI / Rejected</div><div class="kpi-val">{{.Metrics.PnLHHI}} / {{.Metrics.RejectedCount}}</div></div>
    </div>
  </div>

  {{if .HasAudit}}{{if .Audit.BenchmarkSymbol}}
  <div class="card">
    <h2>Benchmark Attribution ({{.Audit.BenchmarkSymbol}})</h2>
    <div class="grid">
      <div class="kpi"><div class="kpi-label">Benchmark CAGR</div><div class="kpi-val">{{printf "%+.2f%%" (mulf .Audit.BenchmarkCAGR 100)}}</div></div>
      <div class="kpi"><div class="kpi-label">Benchmark Sharpe</div><div class="kpi-val">{{printf "%.3f" .Audit.BenchmarkSharpe}}</div></div>
      <div class="kpi"><div class="kpi-label">Tracking Error</div><div class="kpi-val">{{printf "%.2f%%" (mulf .Audit.TrackingError 100)}}</div></div>
      <div class="kpi"><div class="kpi-label">Information Ratio</div><div class="kpi-val">{{printf "%.3f" .Audit.InformationRatio}}</div></div>
      <div class="kpi"><div class="kpi-label">Beta</div><div class="kpi-val">{{printf "%.3f" .Audit.Beta}}</div></div>
    </div>
  </div>
  {{end}}{{end}}

  <div class="card">
    <h2>Equity Curve vs Risk-Free Baseline</h2>
    {{.EquityChartSVG}}
  </div>

  <div class="card">
    <h2>Underwater Drawdown</h2>
    {{.DrawdownSVG}}
  </div>

  {{if .HasMonthly}}
  <div class="card">
    <h2>Monthly Returns Heatmap</h2>
    <table class="heatmap">
      <thead><tr><th>Year</th><th>Jan</th><th>Feb</th><th>Mar</th><th>Apr</th><th>May</th><th>Jun</th><th>Jul</th><th>Aug</th><th>Sep</th><th>Oct</th><th>Nov</th><th>Dec</th><th>YTD</th></tr></thead>
      <tbody>
      {{range .MonthlyRows}}
        <tr><td><strong>{{.Year}}</strong></td>{{range .Months}}<td style="{{.Style}}">{{.Label}}</td>{{end}}<td style="{{.YTD.Style}}">{{.YTD.Label}}</td></tr>
      {{end}}
      </tbody>
    </table>
  </div>
  {{end}}

  {{if .HasTrades}}
  <div class="card">
    <h2>Top-1 Outlier Attribution</h2>
    <table>
      <tbody>
        <tr><td>Best Single Trade Episode</td><td>{{.Top1.EpisodeSymbol}} ({{.Top1.EpisodeDates}})</td><td>{{.Top1.EpisodePnL}}</td></tr>
        <tr><td>Best Symbol Aggregate PnL</td><td>{{.Top1.BestSymbol}}</td><td>{{.Top1.BestSymbolPnL}}</td></tr>
        <tr><td>Total Trade PnL</td><td>All Episodes</td><td>{{.Top1.TotalTradePnL}}</td></tr>
        <tr><td>Top-1 Share / Ex-Top-1 PnL</td><td>{{.Top1.Top1SharePct}}</td><td>{{.Top1.ExTop1PnL}}</td></tr>
      </tbody>
    </table>
  </div>
  {{end}}

  <div class="card">
    <h2>Epistemic Court Propositions (P1–P4)</h2>
    {{range .Propositions}}
    <div class="prop">
      <div class="prop-head">
        <span>P{{.Index}} {{.Name}}</span>
        {{if .Passed}}<span class="badge badge-pass">PASS</span>{{else}}<span class="badge badge-fail">FAIL</span>{{end}}
      </div>
      <div class="prop-sum">{{.Summary}}</div>
      {{if and (not .Passed) .Counterexample}}<div class="prop-ce">{{.Counterexample}}</div>{{end}}
    </div>
    {{end}}
  </div>
</div>
</body>
</html>`))

var compareTmpl = template.Must(template.New("compare").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Multi-Strategy Comparison — parangsae</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; margin: 0; padding: 24px; background: #f1f5f9; color: #0f172a; line-height: 1.5; }
  .wrap { max-width: 1180px; margin: 0 auto; }
  .card { background: #ffffff; border: 1px solid #e2e8f0; border-radius: 10px; padding: 20px; margin-bottom: 18px; }
  h1 { margin: 0 0 6px; font-size: 22px; }
  h2 { margin: 0 0 12px; font-size: 16px; color: #1e293b; border-bottom: 1px solid #e2e8f0; padding-bottom: 6px; }
  .meta { font-size: 13px; color: #475569; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { padding: 8px; border-bottom: 1px solid #e2e8f0; text-align: right; }
  th:first-child, td:first-child, th:nth-child(2), td:nth-child(2), th:nth-child(3), td:nth-child(3) { text-align: left; }
  th { color: #475569; font-weight: 600; background: #f8fafc; }
  .badge { display: inline-block; padding: 2px 8px; border-radius: 999px; font-weight: 700; font-size: 11px; }
  .badge-pass { background: #dcfce7; color: #166534; }
  .badge-warn { background: #fef3c7; color: #92400e; }
  .badge-fail { background: #fee2e2; color: #991b1b; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h1>Multi-Strategy Side-by-Side Comparison (UNCOUNTED)</h1>
    <div class="meta">Track: {{.TrackLabel}} &middot; Window: {{.DateRange}}{{if .BenchmarkSymbol}} &middot; Benchmark: {{.BenchmarkSymbol}}{{end}} &middot; Strategies: {{len .Rows}}</div>
  </div>
  <div class="card">
    <h2>Ranked Performance &amp; Epistemic Summary</h2>
    <table>
      <thead><tr><th>#</th><th>Strategy</th><th>Status</th><th>Final Equity</th><th>Return</th><th>CAGR</th><th>Raw SR</th><th>Excess SR</th><th>DSR</th><th>Max DD</th><th>Trades</th><th>Win Rate</th><th>Rejected</th></tr></thead>
      <tbody>
      {{range .Rows}}
        <tr>
          <td>{{.Rank}}</td>
          <td><strong>{{.Name}}</strong></td>
          <td><span class="badge {{.StatusClass}}">{{.Status}}</span></td>
          <td>{{printf "%.2f" .FinalEquity}}</td>
          <td>{{printf "%+.2f%%" .NetReturnPct}}</td>
          <td>{{printf "%+.2f%%" .CAGRPercent}}</td>
          <td>{{printf "%.3f" .RawSharpe}}</td>
          <td>{{printf "%.3f" .ExcessSharpe}}</td>
          <td>{{printf "%.4f" .DSR}}</td>
          <td>{{printf "%.2f%%" .MaxDDPercent}}</td>
          <td>{{.TotalTrades}}</td>
          <td>{{printf "%.1f%%" .WinRatePct}}</td>
          <td>{{.RejectedCount}}</td>
        </tr>
      {{end}}
      </tbody>
    </table>
  </div>
  <div class="card">
    <h2>Comparative Equity Curves</h2>
    {{.EquitySVG}}
  </div>
</div>
</body>
</html>`))
