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
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/ledger"
)

func runLive(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	modeStr := fs.String("mode", "paper", "execution mode: paper | live")
	confirmLive := fs.Bool("confirm-live", false, "explicit acknowledgement required for --mode=live")
	maxOrderKRW := fs.Int64("max-order-krw", 0, "hard per-order notional cap in KRW")
	maxDailyLossKRW := fs.Int64("max-daily-loss-krw", 0, "hard daily loss kill-switch in KRW")
	strategyFlag := fs.String("strategy", "", "strategy name for live safety verification")
	provenReceipt := fs.String("proven-receipt", "", "path to PROVEN_VALID court verdict JSON")
	allowUnverified := fs.Bool("allow-unverified", false, "explicitly override verified receipt requirement")
	walPath := fs.String("wal", "./data/live/orders.wal.jsonl", "idempotent write-ahead log path")
	detailTy := fs.String("detail-ty", "D004", "OpenDART detail type to poll intraday")
	pollInterval := fs.Duration("poll-interval", 30*time.Second, "intraday disclosure poll interval")
	once := fs.Bool("once", false, "run one reconciliation and poll cycle then exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var mode execution.Mode
	switch strings.ToLower(strings.TrimSpace(*modeStr)) {
	case "paper":
		mode = execution.ModePaper
	case "live":
		mode = execution.ModeLive
	default:
		logger.Error("invalid --mode", "mode", *modeStr)
		return 2
	}

	stratName := strings.TrimSpace(*strategyFlag)
	var receiptPtr *execution.VerifiedReceipt
	if *provenReceipt != "" {
		rec, err := execution.VerifyProvenReceiptFile(*provenReceipt, stratName)
		if err != nil {
			logger.Error("verify --proven-receipt failed", "err", err)
			return 2
		}
		receiptPtr = &rec
	}
	maxOrd, err := fixed.NotionalFromInt(*maxOrderKRW)
	if err != nil {
		logger.Error("invalid --max-order-krw", "err", err)
		return 2
	}
	maxLoss, err := fixed.NotionalFromInt(*maxDailyLossKRW)
	if err != nil {
		logger.Error("invalid --max-daily-loss-krw", "err", err)
		return 2
	}
	flags := execution.LiveSafetyFlags{
		Mode:            mode,
		ConfirmLive:     *confirmLive,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    stratName,
		Receipt:         receiptPtr,
		AllowUnverified: *allowUnverified,
	}
	if err := flags.Validate(); err != nil {
		logger.Error("live safety flags rejected", "err", err)
		return 2
	}

	kisCfg, err := kis.LoadConfigFromEnv(mode)
	if err != nil {
		logger.Error("load kis config failed", "err", err)
		return 1
	}
	brokerClient, err := kis.NewClient(kisCfg)
	if err != nil {
		logger.Error("init kis client failed", "err", err)
		return 1
	}
	wal, err := execution.OpenWAL(*walPath)
	if err != nil {
		logger.Error("open wal failed", "err", err)
		return 1
	}
	defer func() { _ = wal.Close() }()
	guard, err := execution.NewGuardedExecutor(brokerClient, flags, wal)
	if err != nil {
		logger.Error("init guarded executor failed", "err", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	acct, err := brokerClient.FetchAccountState(ctx)
	if err != nil {
		logger.Error("startup broker fetch failed", "err", err)
		return 1
	}
	localLed := ledger.New(acct.Cash, ledger.AccountingFIFO)
	for sym, q := range acct.Positions {
		localLed.Positions[sym] = &ledger.Position{Symbol: sym, Qty: q}
	}
	if err := guard.Reconcile(ctx, localLed, 0); err != nil {
		logger.Error("startup reconciliation failed", "err", err)
		return 1
	}
	logger.Info("startup reconciliation passed", "mode", mode.String(), "cash_ticks", acct.Cash.Ticks(), "positions", len(acct.Positions))

	dartKey, err := opendart.LoadKey()
	if err != nil {
		logger.Error("load opendart key failed", "err", err)
		return 1
	}
	dartClient := opendart.New(dartKey, "")

	seenRcept := make(map[string]bool)
	pollErr := false
	pollOnce := func() {
		today := time.Now().In(time.FixedZone("KST", 9*3600)).Format("20060102")
		resp, err := dartClient.FetchListPage(ctx, today, today, *detailTy, 1)
		if err != nil {
			logger.Error("intraday opendart poll failed", "err", err)
			pollErr = true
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
		if pollErr {
			return 1
		}
		return 0
	}

	ticker := time.NewTicker(*pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("graceful shutdown complete", "mode", mode.String())
			return 0
		case <-ticker.C:
			pollOnce()
		}
	}
}
