package main

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/ledger"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	modeStr := flag.String("mode", "paper", "execution mode: paper | live")
	confirmLive := flag.Bool("confirm-live", false, "explicit acknowledgement required for --mode=live")
	maxOrderKRW := flag.Int64("max-order-krw", 0, "hard per-order notional cap in KRW")
	maxDailyLossKRW := flag.Int64("max-daily-loss-krw", 0, "hard daily loss kill-switch in KRW")
	provenReceipt := flag.String("proven-receipt", "", "path to PROVEN_VALID court verdict JSON")
	allowUnverified := flag.Bool("allow-unverified", false, "explicitly override verified receipt requirement")
	walPath := flag.String("wal", "./data/live/orders.wal.jsonl", "idempotent write-ahead log path")
	detailTy := flag.String("detail-ty", "D004", "OpenDART detail type to poll intraday")
	pollInterval := flag.Duration("poll-interval", 30*time.Second, "intraday disclosure poll interval")
	once := flag.Bool("once", false, "run one reconciliation and poll cycle then exit")
	flag.Parse()

	var mode execution.Mode
	switch strings.ToLower(strings.TrimSpace(*modeStr)) {
	case "paper":
		mode = execution.ModePaper
	case "live":
		mode = execution.ModeLive
	default:
		logger.Error("invalid --mode", "mode", *modeStr)
		os.Exit(2)
	}

	var receiptHash string
	if *provenReceipt != "" {
		h, err := forward.SHA256File(*provenReceipt)
		if err != nil {
			logger.Error("read --proven-receipt failed", "err", err)
			os.Exit(2)
		}
		receiptHash = h
	}
	maxOrd, err := fixed.NotionalFromInt(*maxOrderKRW)
	if err != nil {
		logger.Error("invalid --max-order-krw", "err", err)
		os.Exit(2)
	}
	maxLoss, err := fixed.NotionalFromInt(*maxDailyLossKRW)
	if err != nil {
		logger.Error("invalid --max-daily-loss-krw", "err", err)
		os.Exit(2)
	}
	flags := execution.LiveSafetyFlags{
		Mode:                mode,
		ConfirmLive:         *confirmLive,
		MaxOrderKRW:         maxOrd,
		MaxDailyLossKRW:     maxLoss,
		ProvenReceiptSHA256: receiptHash,
		AllowUnverified:     *allowUnverified,
	}
	if err := flags.Validate(); err != nil {
		logger.Error("live safety flags rejected", "err", err)
		os.Exit(2)
	}

	kisCfg, err := kis.LoadConfigFromEnv(mode)
	if err != nil {
		logger.Error("load kis config failed", "err", err)
		os.Exit(1)
	}
	brokerClient, err := kis.NewClient(kisCfg)
	if err != nil {
		logger.Error("init kis client failed", "err", err)
		os.Exit(1)
	}
	wal, err := execution.OpenWAL(*walPath)
	if err != nil {
		logger.Error("open wal failed", "err", err)
		os.Exit(1)
	}
	guard, err := execution.NewGuardedExecutor(brokerClient, flags, wal)
	if err != nil {
		logger.Error("init guarded executor failed", "err", err)
		os.Exit(2)
	}

	acct, err := brokerClient.FetchAccountState()
	if err != nil {
		logger.Error("startup broker fetch failed", "err", err)
		os.Exit(1)
	}
	localLed := ledger.New(acct.Cash, ledger.AccountingFIFO)
	for sym, q := range acct.Positions {
		localLed.Positions[sym] = &ledger.Position{Symbol: sym, Qty: q}
	}
	if err := guard.Reconcile(localLed, 0); err != nil {
		logger.Error("startup reconciliation failed", "err", err)
		os.Exit(1)
	}
	logger.Info("startup reconciliation passed", "mode", mode.String(), "cash_ticks", acct.Cash.Ticks(), "positions", len(acct.Positions))

	dartKey, err := opendart.LoadKey()
	if err != nil {
		logger.Error("load opendart key failed", "err", err)
		os.Exit(1)
	}
	dartClient := opendart.New(dartKey, "")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	seenRcept := make(map[string]bool)
	pollOnce := func() {
		today := time.Now().In(time.FixedZone("KST", 9*3600)).Format("20060102")
		resp, err := dartClient.FetchListPage(ctx, today, today, *detailTy, 1)
		if err != nil {
			logger.Error("intraday opendart poll failed", "err", err)
			return
		}
		for _, item := range resp.List {
			if seenRcept[item.RceptNo] {
				continue
			}
			seenRcept[item.RceptNo] = true
			px, pxErr := brokerClient.FetchCurrentPrice(ctx, item.StockCode)
			logger.Info("intraday disclosure detected",
				"rcept_no", item.RceptNo,
				"stock_code", item.StockCode,
				"report_nm", item.ReportNm,
				"current_price_ticks", px.Ticks(),
				"price_err", pxErr,
			)
		}
	}

	pollOnce()
	if *once {
		resBytes, _ := json.Marshal(guard.Residuals())
		logger.Info("single cycle complete", "residuals", string(resBytes))
		return
	}

	ticker := time.NewTicker(*pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("graceful shutdown complete", "mode", mode.String())
			return
		case <-ticker.C:
			pollOnce()
		}
	}
}
