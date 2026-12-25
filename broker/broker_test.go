package broker_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestModeSimRefusedOnTradingClients(t *testing.T) {
	if _, err := broker.NewKISClient(broker.KISConfig{
		Mode:      broker.ModeSim,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	}); err == nil {
		t.Fatal("NewKISClient must reject ModeSim")
	}
}

func TestBrokerFacadeVenueWALAndGuardedExecutorWithSim(t *testing.T) {
	simPath := filepath.Join(t.TempDir(), "sim_guard.json")
	initCash, _ := fixed.CashFromInt(10_000_000)
	sb, err := broker.NewSimBroker(broker.SimConfig{Path: simPath, Now: time.Now}, initCash)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })

	wal, err := broker.OpenVenueWAL(filepath.Join(t.TempDir(), "facade.wal.jsonl"), "sim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })

	guard, err := broker.NewGuardedExecutor(sb, broker.LiveSafetyFlags{Mode: broker.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}

	local := ledger.New(initCash, ledger.AccountingFIFO)
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
}

func TestBrokerFacadeHelpersWALSecretsKISAndSim(t *testing.T) {
	if store := broker.LoadSecrets(); store == nil {
		t.Fatal("LoadSecrets returned nil")
	}

	wal, err := broker.OpenWAL(filepath.Join(t.TempDir(), "plain.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}

	kisStore := broker.LoadSecretsFrom(nil, func(k string) string {
		switch k {
		case "KIS_PAPER_APP_KEY":
			return "kis-key"
		case "KIS_PAPER_APP_SECRET":
			return "kis-secret"
		case "KIS_PAPER_ACCOUNT_NO":
			return "12345678-01"
		default:
			return ""
		}
	})
	kisCfg, err := broker.LoadKISConfigFromStore(kisStore, broker.ModePaper)
	if err != nil || kisCfg.AccountNo != "12345678" {
		t.Fatalf("LoadKISConfigFromStore failed: cfg=%+v err=%v", kisCfg, err)
	}
	kisQC, err := broker.NewKISQuoteClient(broker.KISQuoteConfig{
		AppKey:    "kis-key",
		AppSecret: "kis-secret",
	})
	if err != nil || kisQC == nil {
		t.Fatalf("NewKISQuoteClient failed: err=%v", err)
	}

	simPath := filepath.Join(t.TempDir(), "sim_acct.json")
	simCfg := broker.SimConfig{Path: simPath, Now: time.Now}
	initCash, _ := fixed.CashFromInt(1_000_000)
	sb, err := broker.NewSimBroker(simCfg, initCash)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	sb2, err := broker.OpenSimBroker(simCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb2.Close(); err != nil {
		t.Fatal(err)
	}
}
