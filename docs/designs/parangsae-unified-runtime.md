# parangsae 통합 멀티자산 백테스트·실거래 런타임 아키텍처 설계

- **Author**: 김서규
- **Status**: Proposed (`v2` 설계안)
- **Date**: 2026-12-24

## Table of Contents

- [Overview](#overview)
- [The Problem](#the-problem)
- [Goals](#goals)
- [Non-Goals](#non-goals)
- [Critical User Journeys (CUJs)](#critical-user-journeys-cujs)
  - [CUJ 1: 멀티자산 알파 전략의 백테스트 및 `Court` `v2` 검증 (Phase 1)](#cuj-1-멀티자산-알파-전략의-백테스트-및-court-v2-검증-phase-1)
  - [CUJ 2: 검증된 전략의 `Realm` 격리 모의(`EnvPaper`) → 실거래(`EnvLive`) 승격 및 장애 복구 (Phase 2a)](#cuj-2-검증된-전략의-realm-격리-모의envpaper--실거래envlive-승격-및-장애-복구-phase-2a)
  - [CUJ 3: 이종 거래소 현물-선물 헤지 및 멀티슬리브 동시 운용 (Phase 2a–3b)](#cuj-3-이종-거래소-현물-선물-헤지-및-멀티슬리브-동시-운용-phase-2a3b)
- [Technical Plan (Architecture)](#technical-plan-architecture)
  - [1. 계층형 패키지 토폴로지 (Trust Tiers) 및 의존성 방향](#1-계층형-패키지-토폴로지-trust-tiers-및-의존성-방향)
    - [1.1 계층 경계 및 루트 공개 파사드 (`package parangsae`)](#11-계층-경계-및-루트-공개-파사드-package-parangsae)
    - [1.2 Trust Tiers 의존성 그래프 및 모듈 권한 표](#12-trust-tiers-의존성-그래프-및-모듈-권한-표)
  - [2. 수치 커널(`Int128` 스케일 `10^12`) 및 순수 Go Parquet 스트리밍 저장소](#2-수치-커널int128-스케일-1012-및-순수-go-parquet-스트리밍-저장소)
    - [2.1 `Int128` 고정 단일 스케일 (`internal/fixed`)](#21-int128-고정-단일-스케일-internalfixed)
    - [2.2 순수 Go Parquet 스트리밍 저장소 및 포렌식 로그 (`internal/storage/parquet`)](#22-순수-go-parquet-스트리밍-저장소-및-포렌식-로그-internalstorageparquet)
  - [3. 직교 3계층 시장 스펙, Tier 0 공유 값 타입 & Phase 3a 확장 규칙](#3-직교-3계층-시장-스펙-tier-0-공유-값-타입--phase-3a-확장-규칙)
    - [3.1 핵심 스펙 모델 및 Tier 0 공유 타입 (`internal/spec`)](#31-핵심-스펙-모델-및-tier-0-공유-타입-internalspec)
    - [3.2 레지스트리, 기본 스펙 수치, 동적 KRX 템플릿, 라이브 대사 및 Phase 3a 형제 확장 규칙](#32-레지스트리-기본-스펙-수치-동적-krx-템플릿-라이브-대사-및-phase-3a-형제-확장-규칙)
  - [4. 복식부기 원장 (`GL Control` + Phase 2a 실거래 Subledger), 격리 정책 및 마진 엔진](#4-복식부기-원장-gl-control--phase-2a-실거래-subledger-격리-정책-및-마진-엔진)
    - [4.1 계좌 격리 정책 및 원가 추적 규칙](#41-계좌-격리-정책-및-원가-추적-규칙)
    - [4.2 계정과목(CoA), `CrossEquity`/`AccountEquity` & Phase 1 동결 `GLControl` API](#42-계정과목coa-crossequityaccountequity--phase-1-동결-glcontrol-api)
    - [4.3 복식부기 분개 템플릿, 마진 규칙 및 강제청산](#43-복식부기-분개-템플릿-마진-규칙-및-강제청산)
  - [5. 단일 리듀서 런타임, 핵심 인터페이스, 듀얼 실행 프로토콜 및 시계 분리](#5-단일-리듀서-런타임-핵심-인터페이스-듀얼-실행-프로토콜-및-시계-분리)
    - [5.1 순수 결정론적 Core Reducer & Phase 1 동결 API (`internal/runtime`)](#51-순수-결정론적-core-reducer--phase-1-동결-api-internalruntime)
    - [5.2 `SimulatedBacktest` vs `ForensicReplay` 모드, 의사결정 배리어 & `VenueMechanics` 체결·수수료 결정표](#52-simulatedbacktest-vs-forensicreplay-모드-의사결정-배리어--venuemechanics-체결수수료-결정표)
    - [5.3 듀얼 실행 프로토콜 클래스, 정본 전이 매트릭스 & 시계 분리](#53-듀얼-실행-프로토콜-클래스-정본-전이-매트릭스--시계-분리)
  - [6. `Realm` 물리 격리, `WAL-First`, 크래시 안전 컴팩션, KIS 멀티슬리브 합성, Cross-Realm Coordinator](#6-realm-물리-격리-wal-first-크래시-안전-컴팩션-kis-멀티슬리브-합성-cross-realm-coordinator)
    - [6.1 `Realm` OS 격리, 멀티-`Realm` 자격증명 해석 & 실행 포트](#61-realm-os-격리-멀티-realm-자격증명-해석--실행-포트)
    - [6.2 통합 WAL (`WAL-First`), 크래시 안전 인과 복구, 컴팩션, 워치독 & 비상 청산](#62-통합-wal-wal-first-크래시-안전-인과-복구-컴팩션-워치독--비상-청산)
    - [6.3 Cross-Realm Risk Coordinator (Phase 2b) & 전 구간 상관관계 봉투](#63-cross-realm-risk-coordinator-phase-2b--전-구간-상관관계-봉투)
  - [7. 내장 `Causal[T]` 시그널 레이어 & Allowlist `archcheck`](#7-내장-causalt-시그널-레이어--allowlist-archcheck)
    - [7.1 내장 `Causal[T]` 시그널 레이어 (`internal/signal`)](#71-내장-causalt-시그널-레이어-internalsignal)
    - [7.2 Allowlist `archcheck` 강화 (`internal/archcheck` + `spec/arch/policy.json`)](#72-allowlist-archcheck-강화-internalarchcheck--specarchpolicyjson)
  - [8. `Court` `v2` & Ed25519 서명 영수증 보안](#8-court-v2--ed25519-서명-영수증-보안)
    - [8.1 `trials.jsonl` 체인, 체크포인트 가드레일, Commit-Before-Peek & 홀드아웃 분할](#81-trialsjsonl-체인-체크포인트-가드레일-commit-before-peek--홀드아웃-분할)
    - [8.2 P1–P4 `v2` 보강, `TrialRequest`/`Verdict` & 다통화 평가 규약](#82-p1p4-v2-보강-trialrequestverdict--다통화-평가-규약)
    - [8.3 Ed25519 서명 영수증 규약, 라이브 스펙 호환성 & 3계층 코드 버전](#83-ed25519-서명-영수증-규약-라이브-스펙-호환성--3계층-코드-버전)
- [Alternatives Considered](#alternatives-considered)
- [Resolved Design Decisions](#resolved-design-decisions)
- [Non-Functional Requirements](#non-functional-requirements)
- [Risks & Mitigations](#risks--mitigations)
- [Additional Resources](#additional-resources)
- [Future Improvements](#future-improvements)
- [Detailed Implementation Plan](#detailed-implementation-plan)
  - [`v2` CLI 서브커맨드 플래그 및 종료코드 규약](#v2-cli-서브커맨드-플래그-및-종료코드-규약)
  - [Target Files to Create / Modify / Delete](#target-files-to-create--modify--delete)
    - [Phase 0: 빌드 유지 `legacy (v1)` 선행 삭제 및 Allowlist 거버넌스 강화](#phase-0-빌드-유지-legacy-v1-선행-삭제-및-allowlist-거버넌스-강화)
    - [Phase 1: Research & `Court` `v2` (PR 1a 순수 추가 → PR 1b 단일 PR 코어 컷오버)](#phase-1-research--court-v2-pr-1a-순수-추가--pr-1b-단일-pr-코어-컷오버)
    - [Phase 2a: 단일-`Realm` 실거래 승격 — `Realm`, `WAL-First`, KIS/Binance 실거래](#phase-2a-단일-realm-실거래-승격--realm-wal-first-kisbinance-실거래)
    - [Phase 2b: 범용 멀티-`Realm` 헤지 & Cross-Realm Risk Coordinator](#phase-2b-범용-멀티-realm-헤지--cross-realm-risk-coordinator)
    - [Phase 3a: Hyperliquid·토큰화 주식 리서치 규칙 & `Court` `v2` 검증](#phase-3a-hyperliquid토큰화-주식-리서치-규칙--court-v2-검증)
    - [Phase 3b: Hyperliquid L1 CLOB 실거래 어댑터](#phase-3b-hyperliquid-l1-clob-실거래-어댑터)
    - [Cross-Phase: 문서, 스크립트, CI 갱신 (PR별 함께 반영)](#cross-phase-문서-스크립트-ci-갱신-pr별-함께-반영)
  - [Verification Plan](#verification-plan)

---

## Overview

`parangsae`는 KRX(한국거래소) 주식·ETF, 크립토 현물·무기한선물(Perp), 합성/중앙화 거래소(CEX) 토큰화 주식 Perp를 분·시간·일 단위 단일 결정론적 Tier 1 코어(`internal/runtime.Step` + `internal/ledger`)로 통합 실행하며, 동일 바이너리·아키텍처 기준 모의(`EnvPaper`)·실거래(`EnvLive`)의 `ForensicReplay` 0-ULP(Unit in the Last Place, `10^-12` 오차 0) 동치를 핵심 불변식으로 삼는 퀀트 엔진입니다.

1차 목표는 **검증 가능한 알파 발견**(`PROVEN_VALID`)입니다. 버전은 **`legacy (v1)`**·**`v2` (Phase 0–3)**·`v3` (Post-Phase 3)으로 구분하며 `schema_version: 2` 등 스키마 버전은 별도 표기합니다. `v2`는 전면 교체(Clean Break) 위 Alpha-First 단계 배포(`Phase 0 → 1 [PR 1a 순수 추가 → PR 1b 단일 컷오버] → 2a [단일-Realm KIS(한국투자증권)·Binance] → {2b [Cross-Realm Risk Coordinator], 3a [토큰화·Hyperliquid 리서치]} → 3b [Hyperliquid L1 중앙지정가호가창(CLOB) 실거래]`)로 구현합니다.

> **주요 약어**: `LOC`(코드 줄 수), `FX`(외환), `KST`(한국표준시), `JSONL`(JSON Lines), `WS`(WebSocket), `IPC`(프로세스 간 통신), `EVM`(Ethereum Virtual Machine), `AMM`(Automated Market Maker), `DEX`(탈중앙 거래소), `MEV`(최대 추출 가치), `ERC-20`/`SPL`(EVM/Solana 토큰 표준), `HFT`(초단타 매매), `ML`(머신러닝), `SDK`(소프트웨어 개발 키트), `DAG`(방향 비순환 그래프), `FSM`(유한 상태 머신), `OHLCV`(시·고·저·종·거래량), `OOM`(메모리 부족), `fd`(파일 디스크립터), `EMFILE`(fd 소진), `ENOSPC`(디스크 부족), `EIO`(입출력 오류), `LRU`(최근 최소 사용), `PoC`(개념 검증), `NXT`(넥스트레이드), `ODNO`(KIS 주문번호), `FIFO`(선입선출), `DTO`(데이터 전송 객체), `GL`(총계정원장), `CoA`(계정과목), `bps`(`0.01%`), `TIF`(주문 유효기간), `cloid`(Hyperliquid Client Order ID), `CAGR`(연평균 복합 성장률), `ddof`(자유도 보정), `IBKR`(Interactive Brokers), `USD-M`/`Coin-M`(USDT/코인 증거금 선물), `L1`(Layer-1 블록체인 또는 Level-1 최우선 호가), `L2`(Level-2 호가창), `EIP-712`(이더리움 구조 데이터 서명), `AST`(추상 구문 트리), `RSS`(상주 메모리 크기), `E2E`(종단간), `NFR`(비기능 요구사항), `SPOF`(단일 장애점), `2PC`(2단계 커밋), `KMS`/`HSM`(키 관리 서비스/하드웨어 보안 모듈), `PKCS#11`(암호화 토큰 API), `GCD`(최대공약수), `PnL`(손익), `SR`(샤프 비율), `PIT`(시점 기준), `MTM`(시가평가), `WAL`(선행 기입 로그), `HAC`(이분산·자기상관 일관), `DSR`(디플레이티드 샤프 비율), `FMA`(Fused Multiply-Add), `IOC`(Immediate-Or-Cancel), `DMS`(Dead Man's Switch).

---

## The Problem

현재 `legacy (v1)`(915개 Go 파일)은 KRX 일봉/공시 백테스트, `Causal[T]` 인과 장벽, 0-ULP 회계 보존, 117-셀 주문 FSM, 해시체인 `trials.jsonl`을 갖추었으나 다섯 가지 구조적 결함이 누적되어 있습니다.

1. **실행 경로 3원화와 백테스트-실거래 불일치**
   - `internal/engine`, `cmd/parangsae/live*.go`, `internal/sleeves`가 서로 다른 루프·체결 가정을 사용합니다(`live` `tender`/`rights`는 장중 현재가 진입, `Court`는 종가 판단 후 익일 시가 체결).
   - `internal/sleeves` 4패키지(`f1pension`·`instrpcta`·`lftqvqm`·`regimedetector`)는 고정소수점·원장·파일 잠금·`trials.jsonl`을 우회하는 `float64` 구현체이며, `lftqvqm`은 S&P 500 CSV 생존편향과 바 누락 시 0% 반환 결함이 있습니다.
2. **KRX·단일통화 편중과 미연결 다통화/파생 원장**
   - `internal/engine`은 무기한선물(`ErrPerpUnsupported`)·이종통화(`ErrForeignCurrency`)를 거부하고, `internal/ledger` 다통화·FX·파생 1,227 LOC는 미연결(`VerifyMultiConservation` 동어반복, `ConvertFX` 수수료의 `FeesByCurrency` 귀속 누락[`FXFlowByCurrency` 혼입])입니다.
   - `internal/instrument/cost.go`, `internal/ledger/currency.go`, `internal/execution/{dispatch_cap,reconcile_multi}.go`, `internal/engine/{run_fill_exec,run_ingest,holdout}.go`, `internal/court/stale_mark.go`, `internal/streamjsonl/fact.go`, `data/binance_funding.go`, `internal/event/event.go`, `cmd/parangsae/court.go`(`resolveBarMarket`) 12파일(9모듈)이 KRX·KST·KOSPI로 암묵 폴백합니다.
3. **고정소수점 상한과 분봉 확장성 한계**
   - `int64`(`10^8`)는 상한 $\approx \pm 9.22 \times 10^{10}$·소수 8자리로 초저가 크립토·펀딩비·일복리 절사·대형 KRW 오버플로 위험이 있습니다.
   - `[]timeline.Fact`(`Payload any`) 전량 적재·JSONL(100종목×3년 1분봉 ~1.58억 팩트, `~29.4 GiB`) 파싱은 `Court` 최대 36회 스윕(`idle` 1+`base` 1+P1 최대 32+P3 2)과 `2 GiB` 예산에 부적합합니다.
4. **멀티전략·멀티계좌 격리 및 실거래 안전장치 결함**
   - `Ledger` `symbol string` 키잉으로 Spot/Perp 충돌, `internal/engine/allocator_cap.go`는 슬리브별 포지션을 분리하지 못합니다.
   - `--mode=paper`/`--mode=live`가 `./data/live/`를 공유, `internal/execution/wal_replay.go`가 117-셀 전이표 미검증, `internal/execution/dispatch.go:cancelUnsentRetryLocked`가 WAL `fsync` 전 메모리 선행 변이합니다.
   - 킬스위치에 MTM 미실현 손실 누락, `PROVEN_VALID` 영수증은 비서명 SHA-256·상위 `go.mod` 탐색 의존·`--allow-unverified` 우회 가능.
5. **시그널 부재와 가드레일·`Court`의 다자산 비호환**
   - 내장 시그널 부재, `archcheck` `causal_sealed`가 `internal/timeline` 하드코딩이며 `github.com/coder/websocket` 네트워크 효과·`//go:linkname`·`data/` `.go`·내부 `.s` 누락.
   - `Court` 전역 단일 홀드아웃, `internal/eval/returns.go` `collapseEODPoints`, `internal/court/dev_report.go` `tradingDaysPerYear = 252`, `cmd/parangsae/court_flags.go` `--idle-rate-bps` 300 bps, `internal/execution/receipt_live_run.go` `LiveIdleCashRateBps = 300` 고정이 다자산·분봉을 막습니다.

---

## Goals

- **G1 — Alpha-First 단계적 배포**: Phase 0–1 첫 `PROVEN_VALID` 알파 확보 후 [Rollout & Rollback](#non-functional-requirements) 게이트에 따라 단계 승격.
- **G2 — 단일 리듀서 동치성**: I/O-free 단일 리듀서(`internal/runtime.Step` + `Strategy`/`internal/signal`)로 동일 바이너리·아키텍처 기준 온라인(`EnvPaper`/`EnvLive`) 스트림의 `ForensicReplay` 0-ULP 동치(§7.1 FMA 완화 + `ubuntu-latest`/`macos-latest` CI 검증) 보장.
- **G3 — `Int128`(`10^12`) 커널·분봉 스트리밍**: `int64`(`10^8`) 제거($\pm 1.7 \times 10^{26}$, 소수 12자리), 1.58억 1분봉 스트리밍·병렬 스윕 [NFR](#non-functional-requirements) 예산(`HeapInuse <= 2 GiB`) 충족.
- **G4 — 복식부기 원장·계좌/슬리브 독립성**: Phase 1 `Int128` 복식부기 `GL Control`(Selinger 청산 분개: `TradingClearing`/`FXTranslation` 자산별 `ΣDebit == ΣCredit` O(1) 보존) + Phase 2a 마진/파생 1:1 격리 및 KIS `MarginCashOnly` 다중 슬리브(`Σ(Sleeve Subledgers + SYSTEM) == GL Control`, 0-ULP).
- **G5 — 암묵적 KRX/KST 폴백 0건**: `InstrumentID = (VenueID, MarketType, NativeSymbol)` 및 직교 3계층 유효기간별 스펙으로 전 자산군 명시 모델링.
- **G6 — 내장 `Causal[T]` 시그널 레이어**: PIT 유니버스·`MaxAge` 신선도 마스크를 강제하는 시계열·횡단면 연산자를 `float_allowed` 패키지에 제공하고 `CanonicalSpec()`·수치 안정성 강제.
- **G7 — 물리 격리 실거래·Cross-Realm 보호**: `Realm(Env, VenueID, AccountID)` 격리, `WAL-First` 단일 리듀서, MTM+피드정지 킬스위치, Phase 2b Cross-Realm Risk Coordinator, 전 구간 불변 상관관계 ID 구현.
- **G8 — Ed25519 영수증·Allowlist 거버넌스·`Court` `v2`**: `--allow-unverified` 제거, 내장 공개키 Ed25519 검증, `parangsae emergency-flatten --realm <env>/<venue>/<account> --reduce-only` 분리, `archcheck` 강화, `trials.jsonl` 9행 접두사 보존 `Court` `v2`.
- **G9 — Clean Break 부채 제거**: `internal/sleeves` 4패키지, `Alpaca`/`IBKR`/`sim`, 6개 이중 공개 미러 삭제, 3개 루트 패키지 내부 이식(`report/`→`internal/report/`, `strategy/`→`internal/runtime/`, `data/`→`internal/ingest/{binancevision,yahoo,csv}`), 미연결 다통화 원장·`OpenWAL`/`OpenVenueWAL` 이원화·직접 `SubmitOrder` 제거.

---

## Non-Goals

- **NG1 — 일반 EVM/Solana AMM·DEX 및 가스·멤풀·MEV**: `v2` 온체인은 Hyperliquid L1 CLOB(가스 0, trade-only agent key) 한정; 일반 AMM·리오그는 `v3` 보류.
- **NG2 — 백드/래핑 ERC-20·SPL 현물, 인버스(Coin-M) Perp, 규제형 STO(Security Token Offering, 토큰증권)**: `v2`는 선형 Perp(`MarginAsset == QuoteAsset`) 및 합성/CEX 토큰화 주식 Perp 한정; 나머지는 `v3` 보류.
- **NG3 — 슬리브 간 내부 네팅(Internal Cross) 및 이전가격 회계**: 슬리브 독립성·영수증 정합성 유지를 위해 제외.
- **NG4 — 초·밀리초 HFT, 마켓메이킹, 커널 바이패스**: 분·시간·일 단위 전략으로 제한.
- **NG5 — 코어 내 ML 학습·추론**: 규칙·통계 연산자 한정.
- **NG6 — 이종 거래소 합성 포트폴리오 마진**: 물리 계좌 경계 내 단독 산정.
- **NG7 — `legacy (v1)` 바이너리·데이터·SDK 하위 호환**: 비지원(단 `research/prereg/trials.jsonl` 기커밋 9행은 `schema_version: 1` 읽기 디코더로 보존).
- **NG8 — `--mode=live` `--allow-unverified`, CGO, `os/exec`**: 전면 금지.

---

## Critical User Journeys (CUJs)

### CUJ 1: 멀티자산 알파 전략의 백테스트 및 `Court` `v2` 검증 (Phase 1)

- **Given**: KRX ETF·Binance 현물/USD-M Perp PIT 스트리밍 데이터, 3계층 스펙(`InstrumentSpec`/`VenueSpec`/`ListingSpec`), `research/prereg/` 사전등록 문서.
- **When**: 내장 `Causal[T]` 시그널 전략으로 `parangsae court --track=alpha --unlock-holdout=true` 실행.
- **Then**: (1) `archcheck`·`Causal[T]` 통과 후 `Int128`(`10^12`) 복식부기 0-ULP 시뮬레이션, (2) `Court` `v2` P1–P4(`+1 bar`·2× 비용·`UnderlyingCode` O(1) Top-1·HAC DSR·`trials.jsonl` `schema_version: 2`·`(AssetClass, DateRange)` 단회 홀드아웃) 평가, (3) 통과 시 Ed25519 서명 `PROVEN_VALID` 발급, 실패 시 반례 기록·홀드아웃 소진.

### CUJ 2: 검증된 전략의 `Realm` 격리 모의(`EnvPaper`) → 실거래(`EnvLive`) 승격 및 장애 복구 (Phase 2a)

- **Given**: CUJ 1 Ed25519 서명 `PROVEN_VALID` 영수증, `CanonicalSpec()`, 계좌별 `Realm(Env, VenueID, AccountID)` 설정.
- **When**: `--mode=paper` 대사·포렌식 검증 후 `--mode=live` 운용 중 응답 유실 또는 MTM 일일 손실 한도 도달.
- **Then**: (1) `paper`/`live` `Realm`(`0700`)·락·WAL 헤더 검증; 스펙·영수증·`--confirm-live=true` 누락/불일치 거부(`--allow-unverified` 없음), (2) `PRE_SUBMIT`(`StateDispatching`) WAL `fsync` 후 리듀서 전이; 유실 시 `StateUnknownSubmit`/`StateUnknownCancel`·진입 잠금, (3) 일일 MTM·피드 정지 킬스위치(Futures `countdownCancelAll`, Spot 로컬 워치독+IOC)·`parangsae emergency-flatten --realm <env>/<venue>/<account> --reduce-only` 정리, (4) `ForensicReplay` 재투입 시 동일 바이너리·아키텍처 기준 동일 `Intent`·상태 전이 및 0-ULP 재현.

### CUJ 3: 이종 거래소 현물-선물 헤지 및 멀티슬리브 동시 운용 (Phase 2a–3b)

- **Given**: (A, Phase 2a) KIS `MarginCashOnly` 공유 `Realm(EnvLive, KRX, acc_krx)` `--sleeves-config` 복수 슬리브 + `SYSTEM`, Binance 1:1 격리; (B, Phase 2b/3b) `--hedge-group-config` `Realm(EnvLive, BINANCE, acc1)`(현물 롱)·`Realm(EnvLive, HYPERLIQUID, agent1)`(Perp 숏) 등록 및 별도 Hyperliquid 토큰화 주식 Perp `Realm`.
- **When**: (A) KIS 복수 슬리브 동일 종목 반대 주문 시도; (B) 주말 미국장 휴장 오라클 괴리 또는 한쪽 `Realm` 미확정·Halt·강제청산/ADL(Auto-Deleveraging) 진입.
- **Then**: (1) A: `sleeve_guard.go` 반대/교차 사전 차단, 정상 체결 Subledger·`GL Control` 동시 전기(`Σ == GL Control`, 0-ULP); (2) B: `UnderlyingReferenceCalendar` `PreCloseRampSteps[]`(`PreTradeRiskRule`+`PositionRiskRule`)·`UnderlyingClosed`·오라클 가드 작동, Coordinator 반대 진입 즉시 차단 후 확정 청산/ADL `0s`·일반 장애/지연 유예(`60s`/`30s`) 후 대사 확정 수량만 `ReduceOnly` 중립화·미확정 경보; (3) 전 구간 `CorrelationEnvelope` 추적·포렌식 재현.

---

## Technical Plan (Architecture)

### 1. 계층형 패키지 토폴로지 (Trust Tiers) 및 의존성 방향

#### 1.1 계층 경계 및 루트 공개 파사드 (`package parangsae`)

기존 6개 이중 공개 미러 패키지(`fixed/`, `timeline/`, `instrument/`, `engine/`, `court/`, `broker/`)를 삭제하고 루트 3개 패키지를 내부 이식합니다(`report/`→`internal/report/`, `strategy/`→`internal/runtime/`, `data/`→`internal/ingest/{binancevision,yahoo,csv}`; 합계 **기존 9개 공개 패키지**). 저장소는 **내부 5계층(Tier 0–4) + 공개·CLI·검증기(Tier 5), 총 6계층** Go import DAG입니다.

- `internal/court`(Tier 2)는 Tier 3을 임포트하지 않습니다. `CourtCodeVersion`, 영수증 검증, 스트리밍 포트(`FactIterator`, `FactIteratorFactory`, `HoldoutUnlockToken`)는 Tier 2 `internal/forward` 단일 소유이며, Tier 3 `internal/storage/parquet`이 `NewFactIteratorFactory() forward.FactIteratorFactory`를 직접 구현하므로 상위(`cmd/parangsae`, `package parangsae`)는 `HoldoutUnlockToken`·`OpenHoldout` 참조 없이 팩토리를 주입합니다.
- `internal/runtime`(Tier 1, `no_float`)은 `internal/signal`(Tier 1 `float_allowed`)을 임포트하지 않습니다. 상위 전략 계층이 `internal/signal`을 호출해 `QuantizedValue()`로 양자화된 `Int128` 시그널을 읽고 `Intent`를 `internal/runtime.Strategy` 인터페이스 구현체로 주입합니다.
- **루트 파사드 vs CLI 조립 경계 ([D8](#resolved-design-decisions))**:
  - 루트 `package parangsae`(모듈 키 `"."`)는 `examples/`와 외부 Go 연구자를 위한 경량 공개 리서치 파사드(`float_allowed`, GoDoc 허용)이며 `internal/*` 타입 별칭(`type X = internal.X`)을 사용하지 않습니다. `parangsae.Causal[T]`와 `parangsae.CausalFact`는 비공개 봉인 메서드(`sealCausal()`, `unwrapFact()`, `interner()`)를 포함해 외부 위조를 차단하고, `facade_signal.go`가 타입 단언 없이 `ev.unwrapFact()`와 `ev.interner()`로 `internal/signal`에 전달합니다(§7.2의 `emitSingleInterfaceFlow` 모듈 `"."` 예외 규칙 적용).

    ```go
    package parangsae

    type Realm struct { Env, VenueID, AccountID string }
    type InstrumentID struct { VenueID, MarketType, NativeSymbol string }
    type FactKind string
    const (
        FactBar            FactKind = "bar"
        FactFundingRate    FactKind = "funding_rate"
        FactMarkIndex      FactKind = "mark_index"
        FactFXRate         FactKind = "fx_rate"
        FactUniverseStatus FactKind = "universe_status"
        FactSeries         FactKind = "series"
        FactDividend       FactKind = "dividend"
        FactSplit          FactKind = "split"
    )
    type BarData struct { Open, High, Low, Close, Volume, PrevClose string }
    type FundingRateData struct { Rate string }
    type MarkIndexData struct { Mark, Index, UnderlyingRefClose string }
    type FXRateData struct { FromAsset, ToAsset, Rate string }
    type UniverseStatusData struct { Status string } // "listed" | "halted" | "delisted"
    type SeriesData struct { Name, Value, Unit, RevisionID string }
    type DividendData struct { CashPerShare string }
    type SplitData struct { Num, Den int64 }
    type BarInput struct {
        AvailUs                                   int64
        ID                                        InstrumentID
        Open, High, Low, Close, Volume, PrevClose string
        VerifiedRaw                               bool // 비조정 원시 체결가 바는 true 설정
    }
    type SeriesInput struct {
        AvailUs    int64
        ID         InstrumentID // 매크로 공통 시계열 시 zero InstrumentID 허용
        Name       string
        Value      string
        Unit       string // "KRW" | "USD" | "SHARES" | "BPS" | "RATIO" | "INDEX" | "COUNT" (timeline.MetricUnit 7종 매핑)
        RevisionID string
    }
    type Fact struct { /* opaque */ }
    func (f Fact) Kind() FactKind
    func (f Fact) InstrumentID() InstrumentID
    func (f Fact) Bar() (BarData, bool)
    func (f Fact) FundingRate() (FundingRateData, bool)
    func (f Fact) MarkIndex() (MarkIndexData, bool)
    func (f Fact) FXRate() (FXRateData, bool)
    func (f Fact) UniverseStatus() (UniverseStatusData, bool)
    func (f Fact) Series() (SeriesData, bool)
    func (f Fact) Dividend() (DividendData, bool)
    func (f Fact) Split() (SplitData, bool)
    type Intent struct {
        Action              string // "submit" (기본) | "cancel"
        TargetClientOrderID string // Action == "cancel" 시 필수
        Realm               Realm
        InstrumentID        InstrumentID
        Side                string // "buy" | "sell"
        OrderType           string // "market" | "limit" | "stop_limit"
        TIF                 string // "gtc" | "ioc" | "fok" | "post_only" | "day" | "moo" | "moc"
        Qty, LimitPrice, StopPrice string
        ReduceOnly          bool
        LocateID            string // 선택: 온라인 공매도 대차 확인 ID
    }
    type PortfolioView interface {
        DefaultRealm() Realm
        Realms() []Realm // 정규 사전순 정렬
        RealmForInstrument(id InstrumentID) (Realm, bool)
        Cash(realm Realm, asset string) string
        FreeMargin(realm Realm, asset string) (string, error)
        PositionQty(realm Realm, id InstrumentID) string
        HeldInstruments(realm Realm) []InstrumentID // 사전순 정렬
        MarkPrice(id InstrumentID) (string, bool)
        WorkingOrders(realm Realm, id InstrumentID) []string
        Equity(realm Realm, quoteAsset string) (string, error)
    }
    type Causal[T any] interface {
        AvailableTs() int64
        Value() T
        sealCausal()
    }
    type CausalFact interface {
        Causal[Fact]
        unwrapFact() timeline.Causal[timeline.Fact]
        interner() spec.InstrumentInterner
    }
    type SignalOperator interface {
        Step(ev CausalFact) error
        Ready() bool
        Value(availUs int64) (Causal[map[InstrumentID]string], error) // 내부적으로 signal.CausalOperator.QuantizedValue(availUs, fixed.RoundTrunc) 호출
        CanonicalSpec() string
        unwrapOperator() signal.CausalOperator // 외부 구현 위조 및 타입 단언 차단용 비공개 봉인 메서드
    }
    type VolTargetConfig struct { TargetVolBps, MaxWeightBps, MaxGrossBps int; MaxAge time.Duration }
    type Regime4AxisConfig struct {
        MinDwellDays, HamiltonP00Bps, HamiltonP11Bps                     int
        HamiltonLowSigmaMultBps, HamiltonHighSigmaMultBps                int
        HamiltonInitialSigmaBps, HamiltonSigmaFloorBps, HamiltonSigmaCeilingBps int
        HamiltonBaselineWindow, RVShortWindow, RVLongWindow              int
        ERShortWindow, ERLongWindow, DrawdownWindow, CorrWindow          int
        InflationCorrBps, RiskOffBTCStockBps                             int
        CarryRichAPRBps, CarryNeutralFloorAPRBps                         int
        EquityID, BondID, BTCID                                          InstrumentID
        FundingIDs                                                       []InstrumentID
        FundingPeriodsPerYear                                            int    // len(FundingIDs) > 0 시 > 0 필수(예: Binance 8h 1095, Hyperliquid 1h 8760)
        VIXSeries, VIX3MSeries                                           string // 선택: FactSeries VIX/VIX3M 시계열명(미지정 시 vix=0, vixSlope=0.90 폴백)
    }
    func NewSMAOperator(window int) (SignalOperator, error)
    func NewEMAOperator(window int) (SignalOperator, error)
    func NewVolOperator(window, periodsPerYear int) (SignalOperator, error)
    func NewFundingCarryOperator(window, periodsPerYear int, maxAge time.Duration) (SignalOperator, error)
    func NewCSRankOperator(src SignalOperator, maxAge time.Duration) (SignalOperator, error)
    func NewCSZScoreOperator(src SignalOperator, maxAge time.Duration) (SignalOperator, error)
    func NewWinsorizeOperator(src SignalOperator, limitBps int, maxAge time.Duration) (SignalOperator, error)
    func NewVolTargetWeightsOperator(src, volOp SignalOperator, cfg VolTargetConfig) (SignalOperator, error)
    func NewRegime4AxisOperator(cfg Regime4AxisConfig) (SignalOperator, error)
    type Strategy interface {
        OnFact(ev CausalFact, view PortfolioView) error
        OnDecision(availUs int64, view PortfolioView) ([]Intent, error)
        CanonicalSpec() string
    }
    type BacktestConfig struct {
        SpecDir              string // 미지정("") 시 //go:embed spec/markets/*.json 사용
        DevManifestPath      string // Facts와 상호 배타(둘 다 지정하거나 둘 다 비우면 에러 반환)
        Facts                []Fact
        BarInterval          string                      // 인메모리 Facts 시 필수("1m"|"5m"|"15m"|"1h"|"1d")
        DefaultRealm         Realm                       // 다중 Realm 인메모리 실행 시 필수(단일 Realm 시 자동 추론)
        Boards               map[InstrumentID]string     // 선택: 동적 KRX Board 지정
        InstrumentRealms     map[InstrumentID]Realm      // 선택: 다중 Realm 종목 라우팅
        InitialCapital       map[Realm]map[string]string // realm -> asset -> decimal string
        ReportingCurrency    string
        FillDelayBars        int    // <= 0 시 기본값 1 적용(명시적 0-바 테스트는 internal/runtime 전용)
        CostStressMultiplier int    // <= 0 시 기본값 1 적용
        LiquidityPolicy      string // "" 시 기본값 "auto" 적용
        MaxParticipationBps  int    // <= 0 시 기본값 1000 적용
    }
    type CourtConfig struct {
        BacktestConfig
        StrategyID, Track, HypothesisID, AssetClass, PreregPath, PreregSHA256, ScratchTrialLogPath string
        BenchmarkID                                                                                InstrumentID
        EvalReturnInterval                                                                         string // 기본 "1d"
    }
    type BacktestResult struct {
        FinalEquity, NetExcess, MaxDrawdown  string
        TradeCount, FillCount, RejectedCount int
        ConservationOK                       bool
    }
    type CourtVerdict struct { Status string; PropositionsPassed []string; ReceiptJSON []byte }
    func FormatVerdict(v CourtVerdict) string
    func NewBarFact(in BarInput) (Fact, error)
    func NewDividendFact(availUs int64, id InstrumentID, cashPerShare string) (Fact, error)
    func NewSplitFact(availUs int64, id InstrumentID, num, den int64) (Fact, error)
    func NewFundingRateFact(availUs int64, id InstrumentID, rate string) (Fact, error)
    func NewMarkIndexFact(availUs int64, id InstrumentID, mark, index string) (Fact, error) // Phase 1 파사드는 UnderlyingRefClose="0" 고정
    func NewFXRateFact(availUs int64, fromAsset, toAsset, rate string) (Fact, error)
    func NewUniverseStatusFact(availUs int64, id InstrumentID, status string) (Fact, error)
    func NewSeriesFact(in SeriesInput) (Fact, error)
    func LoadOHLCVCSV(r io.Reader, id InstrumentID, specDir string) ([]Fact, error)
    func MarketBuy(realm Realm, id InstrumentID, qty string) (Intent, error)
    func MarketSell(realm Realm, id InstrumentID, qty string) (Intent, error)
    func CancelOrder(realm Realm, clientOrderID string) Intent
    func RebalanceWeights(view PortfolioView, realm Realm, quoteAsset string, weights map[InstrumentID]float64) ([]Intent, error)
    func RunBacktest(cfg BacktestConfig, s Strategy) (BacktestResult, error)
    func RunCourt(cfg CourtConfig, factory func() Strategy) (CourtVerdict, error)
    ```

    - `LoadOHLCVCSV`는 `internal/ingest` 비의존으로 헤더 `date,open,high,low,close,volume`(+ 선택 `symbol`, `prev_close`) UTF-8 CSV를 직접 파싱합니다. `date`는 `YYYY-MM-DD`(해당 `VenueID` `ExecutionCalendar.SessionCloseMicros` 변환) 또는 RFC 3339 UTC를 허용하며, `specDir == ""` 시 `//go:embed spec/markets/*.json`(`fs.Sub(embeddedMarketsFS, "spec/markets")` → `spec.LoadRegistryFS`)으로 캘린더를 로드합니다. `id.NativeSymbol == ""`이면 `symbol` 컬럼으로 다중 심볼 분기, 비공백이면 해당 심볼만 필터링하고 `(SourceAvailable, CanonicalInstrumentID)` 정렬 후 동일 `(InstrumentID, SourceAvailable)` 중복 시 에러를 반환합니다.
    - `MarketBuy`/`MarketSell`은 `Intent{Action: "submit", OrderType: "market", TIF: ""}`을 반환하며 파사드 어댑터가 `OrderType == "market" && TIF == ""`을 `RebalanceWeights`와 동일 규칙(`"day" ∈ AllowedTIFs ? "day" : "ioc"`)으로 해석합니다. `RebalanceWeights`는 정렬 종목 순회·`NaN`/`Inf`/음수/합계 `> 1` 거부 후 `Int128` 양자화·`MulDivFloor` 라운딩으로 매도 `Intent`를 매수보다 선행 방출합니다. 비공개 선택 인터페이스 `rebalanceMetaView`로 활성 `ListingSpec.{LotStep, TakerFeeBps, SlippageBps}`·`VenueSpec.AllowedTIFs`를 조회(미구현 모의 폴백: `LotStep = 1`, `reserveBps = 100`, `AllowedTIFs = ["day"]`)해 목표 수량 `floor_lotStep(equity × w_i / mark_i)`, 매수는 `reserveBps = TakerFeeBps + SlippageBps` 차감 후 가용 `SettledCash` 이내 `LotStep` 배수 클램프(미포함 보유 전량 매도, 미수신 가격 스킵), `OrderType: "market"`, `TIF`: `"day" ∈ AllowedTIFs ? "day" : "ioc"`를 방출합니다.
    - `RunBacktest`는 `runtime.RunConfig.EvalReturnInterval = "1d"`를 전달하고 `parangsae.go`에서 `RunResult.EquityCurve`로 `MaxDrawdown`을 직접 산출해 `"."`의 `internal/eval` 비의존(8개 의존 경계)을 유지합니다.
    - `RunCourt`는 외부 Go 모듈에서 `strategy_code_sha256: ""`·스크래치/무로그 전용(`UNCOUNTED_PASS` / `AUDIT_PASS` / `REFUTED` / `AUDIT_FAIL`만 반환; 정규 `trials.jsonl`·`DEV_PASS`·홀드아웃 해제·Ed25519 서명은 `cmd/parangsae court` 전용)으로 실행합니다:
      - *비기본 백테스트 파라미터 거부*: `CourtConfig`가 임베드한 `BacktestConfig`의 `FillDelayBars > 1` 또는 `CostStressMultiplier > 1`을 지정하면 에러로 거부합니다(`Court`는 기본 `1`-bar 및 P3 `+1 bar`/`2×` 스트레스를 강제).
      - *인메모리 `Facts` 정렬·해시*: `RunBacktest`/`RunCourt` 모두 인메모리 `BacktestConfig.Facts`(`DevManifestPath == ""`)를 실행 전 §2.2 정본 키로 결정론적 정렬(중복 팩트 시 에러)합니다. `RunCourt`는 `forward.NewMemoryFactIteratorFactory`로 `DevManifestPath = "memory://dev"`와 `ManifestSHA256 = sha256(forward.CanonicalJSONBytes(metaJSON) || stream_facts_digest)`(`metaJSON`은 `ManifestSHA256` 제외 `Interner.Entries()`·매니페스트 요약 DTO 바이트, `stream_facts_digest`는 각 `timeline.Fact`의 big-endian 헤더 [`SourceEvent`, `SourceAvailable`, `LocalReceived`, `IngestSeq`, `InstrumentKey`, `Flags`, `Kind`] + `6×Slot[i].Bytes16()` + `aux != nil` 정규 바이트의 SHA-256)를 산출합니다.
      - *무로그·생성자·어댑터 규약*: 무로그(`ScratchTrialLogPath == ""`, 내부 `court.TrialRequest.TrialLog` 제로값) `Track == "alpha"`는 `PreregPath`/`PreregSHA256` 생략을 허용합니다(`UNCOUNTED_PASS` 또는 `REFUTED` 반환). 인메모리 생성자는 `SourceEvent = AvailUs`로 고정하고 동적 KRX 종목의 `Boards[id]` 미지정 시 에러를 반환합니다. 파사드 `parangsae.Strategy` → `runtime.Strategy` 어댑터는 8종 파사드 `FactKind`만 `OnFact`로 전달(비-파사드 `timeline.FactKind` 스킵)하고 `OnWarmupFact`를 `OnFact`로 위임하며 `Ready()`는 항상 `true`, `Snapshot`/`Restore`는 no-op로 고정합니다.
  - `cmd/parangsae`(모듈 `cmd`)는 `internal/*`(Tier 0–4) 직접 조립 Composition Root입니다. `examples`는 `"."`만 의존하고, `benchmarks`는 `spec/arch/policy.json`에서 `internal/{fixed,timeline,spec,ledger,runtime,court,forward,storage/parquet}` 직접 의존을 허용합니다.
- **KIS 단일 패키지 공유**: `internal/venue/kis`(Tier 4)는 Phase 1에 읽기 전용 `market_net`(`QuoteClient`·`FetchSymbolMeta`·`DualDailyBar`·`CredentialStatus`), Phase 2a에 `exec_net`·주문 파일을 추가하며 토큰 캐시는 `internal/secrets.{ReadSecureFile,WriteTokenCacheFile}`에 위임해 `fs_write` 권한 없이 중복을 제거합니다.

#### 1.2 Trust Tiers 의존성 그래프 및 모듈 권한 표

```mermaid
flowchart TD
    subgraph T5["Tier 5: Public Surface, CLI & Enforcer"]
        EX["examples"]
        BENCH["benchmarks"]
        SDK["package parangsae (Module Key '.', Thin Research Facade)"]
        CLI["cmd/parangsae (Module Key 'cmd', Composition Root)"]
        ARCH["internal/archcheck (Allowlist Static Verifier)"]
    end

    subgraph T4["Tier 4: Leaf Venue & Ingest Adapters"]
        V_KIS["internal/venue/kis (P1 Read / P2a Exec)"]
        V_BIN["internal/venue/binance (Phase 2a)"]
        V_HL["internal/venue/hyperliquid (Phase 3b)"]
        V_HTTP["internal/venue/venuehttp"]
        ING["internal/ingest/*"]
    end

    subgraph T3["Tier 3: Storage, Secrets & Live Execution Shell"]
        STOR["internal/storage/parquet"]
        SEC["internal/secrets"]
        EXEC["internal/execution (Phase 2a/2b)"]
    end

    subgraph T2["Tier 2: Epistemic Court, Eval & Reporting"]
        COURT["internal/court"]
        EVAL["internal/eval"]
        FWD["internal/forward"]
        REP["internal/report"]
    end

    subgraph T1["Tier 1: Pure Deterministic Core"]
        SIG["internal/signal (float_allowed)"]
        EVT["internal/event"]
        RUN["internal/runtime"]
        LED["internal/ledger"]
    end

    subgraph T0["Tier 0: Zero-Effect Kernel"]
        FIX["internal/fixed (Int128 10^12)"]
        TL["internal/timeline"]
        SPEC["internal/spec"]
        TOK["internal/tokenizedspec (Phase 3a)"]
        HLM["internal/hlmargin (Phase 3a)"]
    end

    EX --> SDK
    BENCH --> COURT
    BENCH --> STOR
    BENCH --> RUN
    BENCH --> FWD
    BENCH --> LED
    BENCH --> SPEC
    BENCH --> TL
    BENCH --> FIX
    CLI --> T4
    CLI --> T3
    CLI --> T2
    CLI --> T1
    CLI --> T0
    SDK --> COURT
    SDK --> SIG
    SDK --> RUN
    SDK --> STOR
    SDK --> FWD
    SDK --> TL
    SDK --> SPEC
    SDK --> FIX

    V_KIS --> V_HTTP
    V_BIN --> V_HTTP
    V_HL --> V_HTTP
    V_KIS -. Phase 2a .-> EXEC
    V_BIN --> EXEC
    V_HL --> EXEC
    V_KIS --> SEC
    V_BIN --> SEC
    V_HL --> SEC
    V_HTTP --> SPEC
    ING --> V_HTTP
    ING --> FWD
    ING --> EVT
    ING --> SEC
    ING -. Phase 2a .-> EXEC

    EXEC --> RUN
    EXEC --> LED
    EXEC --> FWD
    STOR --> FWD
    STOR --> SPEC
    SEC --> FWD
    SEC -. Phase 2a .-> SPEC

    COURT --> RUN
    COURT --> LED
    COURT --> EVT
    COURT --> EVAL
    COURT --> FWD
    REP --> COURT
    REP --> EVAL
    REP --> FWD
    REP --> RUN
    REP --> SPEC
    EVAL --> TL
    EVAL --> SPEC
    EVAL --> FIX
    FWD --> SPEC

    SIG --> TL
    SIG --> SPEC
    EVT --> TL
    EVT --> SPEC
    RUN --> LED
    RUN --> EVT
    LED --> SPEC

    TOK --> SPEC
    HLM --> SPEC
    SPEC --> TL
    TL --> FIX
```

*(위 다이어그램은 `CLI`의 21개 하향 화살표를 계층 서브그래프로, Tier 0–4 직결 간선을 인접 계층 중심으로 요약합니다. `spec/arch/policy.json`의 `allowed_dependencies`는 비전이 직접 임포트 검사 기준이므로 금지 간선[`EXEC→STOR`, `COURT→SIG` 등]을 제외한 각 모듈의 실제 직접 임포트(`internal/{spec,timeline,fixed}` 쌍 포함) 전수를 등록합니다.)*

`spec/arch/policy.json` 모듈 등록 단위는 기본 2-세그먼트(`internal/<name>`, Phase 3a 형제 패키지 `internal/tokenizedspec`·`internal/hlmargin` 포함)로 하되, 권한·의존성 격리가 필요한 리프 패키지 5개(`internal/storage/parquet`, `internal/venue/venuehttp`, `internal/venue/kis`, `internal/venue/binance`, `internal/venue/hyperliquid`)는 3-세그먼트 모듈로 명시 등록하고, 최상위 모듈 키는 기존 저장소 규약에 맞춰 `"."`(루트 `parangsae`), `cmd`(`cmd/parangsae`), `examples`, `benchmarks`로 등록합니다(`internal/ingest/*` 하위 패키지는 공통 모듈 `internal/ingest`로 매핑).

| Tier | `policy.json` 모듈 키 | `allowed_effects` | `allowed_capability_callers` / 특수 정책 | 핵심 책임 |
| :--- | :--- | :--- | :--- | :--- |
| **Tier 0** | `internal/fixed`, `internal/timeline`, `internal/spec`, `internal/tokenizedspec` (Phase 3a), `internal/hlmargin` (Phase 3a) | 없음 | `no_float`, `no_clock_wall` | `Int128`(스케일 `10^12`), 봉인 `Causal[T]`·압축 `Fact`, 직교 3계층 스펙·`Env`/`Realm`/`CorrelationEnvelope`·`InstrumentInterner`, Phase 3a 형제 확장 규칙 |
| **Tier 1** | `internal/ledger`, `internal/event`, `internal/runtime` | 없음 | `no_float`, `no_clock_wall`, `fact_seal`(`runtime`) | 복식부기 원장(`GL Control`), 공시 파서, 순수 리듀서·정본 주문 FSM, 시뮬레이션 `VenueMechanics` |
| **Tier 1 (Float)** | `internal/signal` | 없음 | `float_allowed`, `causal_combinator`, `no_clock_wall` | 시계열·횡단면 규칙/통계 시그널, PIT 유니버스, `QuantizedValue()`, `CanonicalSpec()` |
| **Tier 2** | `internal/eval`, `internal/court`, `internal/forward`, `internal/report` | `fs_write`(`forward`, `report`) | `float_allowed`(`eval`, `court`, `report`), `no_float`(`forward`), `holdout_mint`(`court`), `holdout_read`(`court`, `forward`) | P1–P4 `v2` 판정, HAC DSR, `trials.jsonl` 체인, `CourtCodeVersion`/임베드 공개키 영수증 검증·`FactIteratorFactory`/`HoldoutUnlockToken`(`forward`), 리포트 |
| **Tier 3** | `internal/execution` (Phase 2a/2b), `internal/storage/parquet`, `internal/secrets` | `fs_write`(`execution`, `storage/parquet`, `secrets`), `env`(`secrets`) | `parquet_io`+`holdout_read`(`storage/parquet`, first-party `no_float`), `local_ipc`(`execution`, `"unix"` 전용), `no_float`(`execution`, `secrets`) | `Realm` OS 래퍼·`WAL-First`·KIS 슬리브 배분/가드·Coordinator, Parquet 스트리밍·홀드아웃 구현, 키/자격증명·토큰 캐시 단일 소유 |
| **Tier 4** | `internal/venue/venuehttp`, `internal/venue/kis`, `internal/venue/binance` (Phase 2a), `internal/venue/hyperliquid` (Phase 3b), `internal/ingest` | `market_net`(`ingest`, `venue/*`), `exec_net`(`venue/kis`(Phase 2a), `venue/binance`(Phase 2a), `venue/hyperliquid`(Phase 3b)), `fs_write`(`ingest`) | `read_rpc_post`(`venue/venuehttp`), `tx_sign`(`venue/hyperliquid`), `no_float` | KIS(P1 읽기/P2a 주문)·Binance·Hyperliquid 전송·서명·피드, OpenDART/fchart/Vision 수집 |
| **Tier 5** | `"."`(루트 `parangsae`), `cmd`, `examples`, `benchmarks`, `internal/archcheck` | 없음(하위 계층 위임; `os.Stdout`/`os.Stderr` 표준 스트림 예외) | `float_allowed`(`"."`, `examples`, `benchmarks`), `no_float`(`cmd`), GoDoc 허용(`"."`, `examples`, `benchmarks`), `internal/archcheck`(저장소 정적 검증기 자체로 정책·효과 검사 대상 외) | 경량 공개 파사드, CLI Composition Root, 예제·벤치마크, Allowlist 아키텍처 검증기 |

### 2. 수치 커널(`Int128` 스케일 `10^12`) 및 순수 Go Parquet 스트리밍 저장소

#### 2.1 `Int128` 고정 단일 스케일 (`internal/fixed`)

- `v2`는 `legacy (v1)`의 `int64` 도메인 래퍼(`Price`, `Qty`, `SignedQty`, `Cash`, `Notional`, `Ratio`)를 전부 제거하고 모든 금액·가격·수량·펀딩률·수수료를 단일 스택 값 타입 **`type Int128 struct { hi int64; lo uint64 }`**(고정 스케일 `10^12`, 1 ULP = `10^-12`)로 통일합니다(`Bps`, `SignedBps`, `RoundMode` 보조 타입 병행; 미사용 래퍼 0건으로 `deadcode` 준수).
- 정수부 최대 $\pm 1.7 \times 10^{26}$ 범위와 소수점 12자리(KRX·USD·USDT·BTC/ETH·Hyperliquid 펀딩비 정밀도)를 단일 산술로 표현합니다.
- 곱셈·나눗셈은 메서드 `(a Int128).MulDivTrunc(b, denom Int128) (Int128, error)`, `(a Int128).MulDivFloor(...)`, `(a Int128).MulDivCeil(...)` 및 양자화 반올림 모드 enum **`type RoundMode uint8`**(`RoundTrunc | RoundFloor | RoundCeil`)로 제공하며, `math/bits` 기반 256-bit 중간 연산(`uint256`)으로 오버플로 시 래핑 없이 `ErrOverflow`를 반환합니다. PR 1a `int128.go`는 기존 `fixed.go`의 `const Scale`·패키지 `MulDiv*`와 충돌하지 않도록 상수 `const ScaleInt128Val int64 = 1_000_000_000_000`, `ScaleInt128`, 메서드 `(Int128).MulDiv*`, `ParseInt128`/`FormatInt128`/`MarshalJSON`/`UnmarshalJSON`, `ErrPrecisionLoss`, `SignedBps`, `RoundMode`를 순수 추가하고, PR 1b에서 `legacy (v1)` `int64` `Scale`/`MulDiv*`를 제거하며 `const Scale int64 = 1_000_000_000_000`으로 승격합니다.
- **연산별 라운딩 모드 및 경계 규약**:
  - 매수 명목금액: `MulDivCeil` (보수적 현금 차감), 매도 명목금액: `MulDivFloor` (보수적 현금 수취), 수수료·거래세: `MulDivCeil`, 슬리피지: 매수 `px + MulDivCeil(px, bps, 10000)`·매도 `max(1 ULP, px - MulDivCeil(px, bps, 10000))`(결과 체결가 최소 1 ULP 하한 클램프)으로 적용합니다.
  - 펀딩 정산·배당 단주 현금정산(Cash-in-Lieu, CIL): 부호 있는 현금흐름 기준 `MulDivFloor` (지급은 음수이므로 $-\infty$ 방향 절댓값 올림, 수취는 양수이므로 내림; 양수 크기 기준 연산 시 지급 `MulDivCeil`·수취 `MulDivFloor`와 동치)를 적용합니다. 음수 피연산자에서 `Floor`는 $-\infty$ 방향, `Ceil`은 $+\infty$ 방향, `Trunc`는 `0` 방향 절사로 고정합니다.
  - **비율 타입 분리 및 체크 산술**:
    - 스케일·변환 상수 및 기본 산술: `const Scale int64 = 1_000_000_000_000`, `const BpsDenom int64 = 10_000`(기존 `mezzanine`/`court_flags`/`strategy_common` 유지), `ScaleInt128` (`Int128`), 생성·변환 메서드 `Int128FromInt(n int64) (Int128, error)`(`n × 10^12`), `Int128FromRaw(raw int64) Int128`(비정규 원시 스케일 값), `RawToInt64() (int64, error)`(128-bit 원시 정수 변환, `corp_actions` GCD용, 초과 시 `ErrOverflow`), `WholeInt64() (int64, error)`(0 방향 절사 정수부, 주식 수량·원화용), 오버플로 검사 산술 `(a Int128).Add(b Int128) (Int128, error)`, `Sub(b Int128) (Int128, error)`, `Neg() (Int128, error)`, `Abs() (Int128, error)`, `(a Int128).FeeCeil(bps Bps) (Int128, error)`, `(a Int128).ScaleBpsFloor(bps Bps) (Int128, error)`, `ApplySlippage(px Int128, bps Bps, isBuy bool) (Int128, error)`, 비교·직렬화 `Cmp`/`Sign`/`IsZero`/`Bytes16`/`FromBytes16`, 및 교차곱 비교용 `BigInt() *big.Int`(`internal/venue/kis/adj_factor.go` 사용)를 제공합니다.
    - `fixed.Bps` vs `fixed.SignedBps`: 수수료·슬리피지·한도 비율용 `fixed.Bps`(`type Bps struct { ticks int64 }`)는 `NewBps(v int64) (Bps, error)`·`UnmarshalJSON`·`FeeCeil`·`ScaleBpsFloor` 전 경로에서 `[0, 10000]`을 강제하며, 컴파일 타임 상수·에러 없는 도메인 규칙용 **`BpsZero` (`0`)**, **`BpsFull` (`10000`)**, **`MustBps(v int64) Bps`**(범위 이탈 시 패닉; 정적 상수 리터럴 전용)를 제공합니다. 음수나 100% 초과 비율(`rights.RightsOfferingDoc.DiscountBps`, `tender.DiscountBps`, `contract.Doc.SalesRatioBps`, `event.ParsePctBps`, 공매도 유지담보비율 `ListingSpec.ShortMaintenanceCollateralBps`)은 부호·무제한 타입 **`fixed.SignedBps`**(기저 `int64`)로 분리합니다. 기존 `fixed.Bps` 필드를 유지하는 `internal/event/ownership/ownership.go`(`Doc.{PrevRatioBps,CurrRatioBps}`, `parseAnchorPctBps`)와 `internal/event/mezzanine/refix.go`(`Doc.FloorRefixBps`, `extractFloorBps`)는 `event.ParsePctBps` 결과를 `fixed.NewBps(b.Int64())`로 변환하며 범위 `[0, 10000]` 이탈 시 `ok = false`로 거부합니다.
    - 정수·유리수 체크 산술: `legacy (v1)` `fixed.CheckedAdd`/`CheckedSub`/`CheckedMul`을 `CheckedAddInt64`/`CheckedSubInt64`/`CheckedMulInt64`로 교체(`internal/event/{parse.go,won.go}`, `internal/event/ownership/ownership.go`, `internal/ingest/opendart/corp_actions.go`, `cmd/parangsae/{strategy_common.go,strategy_events.go,strategy_rebalance.go,strategy_monthly_etf_history.go,strategy_monthly_etf_rules.go,reconcile_split.go}` 호출부 동기 전환)하고, 정확한 유리수 분할/병합 비율(`opendart.CorpActionEvent.{Num,Den}`, `ledger.CorpActionPosting.{Num,Den}`)은 `int64`를 유지해 1:3 분할 절사를 방지합니다. 기존 `rights.RightsOfferingDoc.AllotRatioTicks int64`는 `AllotRatio fixed.Int128`(소수점 12자리, `TheoreticalExRightsPrice` 파라미터 포함; `internal/event/rights/{allot.go,extract.go,rights.go}`의 `truncateDecimal8` → `truncateDecimal12` 전환)로 개명·전환하고, `opendart/corp_parse.go` 10진 비율은 소수 **12자리** 초과 절사 후 `fixed.ParseInt128`로 `(fixed.Int128, bool)` 파싱한 뒤 `computeFricRatio`(`(ScaleInt128.Add(ratio), ScaleInt128)`)와 `parsePiicCandidate`(`(ratio, ScaleInt128)`)에서 GCD 기약분수화 + `RawToInt64()` 체크 변환으로 `(Num, Den int64)`를 산출합니다.
  - 거래소 호가단위·로트 양자화 및 분할 계산의 1 ULP 미만 잔여값은 명시적 `RoundingDust` 계정에 분개하며, **전표당 `|RoundingDust| <= 1 ULP` 상한**을 검증해 산술 버그가 `RoundingDust`로 미검출되는 것을 차단합니다.
- **JSON 10진 문자열 직렬화 규약**: `v2` 직렬화(`WALRecord`, 스냅샷, `trials.jsonl` `schema_version: 2`, 영수증)는 정규 10진 문자열을 사용합니다. 직렬화 시 불필요한 소수부 후행 `0`을 제거하며(`"100.5"`, `"0"`), 파싱 시 지수 표기(`1e5`), 선행 `+` 부호, 소수점 12자리 초과 입력은 즉시 에러(`ErrPrecisionLoss`)를 반환합니다. 외부 거래소 피드 어댑터에서만 `ParseQuantize(s string, step fixed.Int128, mode RoundMode) (fixed.Int128, error)`(과학적 표기 `"1e-8"` 허용, `step > 0`이면 `step` 배수로 `mode` 양자화, `step == 0`이면 12자리 양자화)를 사용합니다.

#### 2.2 순수 Go Parquet 스트리밍 저장소 및 포렌식 로그 (`internal/storage/parquet`)

- `[]timeline.Fact`(`Payload any` 박싱) 전체 메모리 적재와 JSONL(100종목×3년 24/7 1분봉, ~200 B/행 기준 추정 약 29.4 GiB) 파싱 병목을 제거하기 위해 **Simulated Backtest/`Court`용 정렬 Parquet**과 **`EnvPaper`/`EnvLive` 기록·`ForensicReplay` 공용 세그먼트 회전 통합 WAL**의 저장·정렬 계약을 분리합니다([D2](#resolved-design-decisions)).
  - **Simulated Backtest / `Court` 파티션 Parquet (`internal/storage/parquet`)**:
    - *파티션·정렬·중복 판정 키*: 파티션 키를 `(FactKind, YYYY-MM)`(`SourceAvailable` UTC 월)으로 고정합니다. 정렬·k-way 병합 비교 키는 **`(SourceAvailable, FactKindPriority, SourceEvent, CanonicalInstrumentID, FactDiscriminator, IngestSeq)`** 순으로 고정하며, `FactDiscriminator`는 `Series`=`(SeriesName, RevisionID)`, `Disclosure`=`RceptNo`, `CorpAction`=`SubKind`, `BookL2Snapshot`/`BookL2Delta`/`TradeTick`=`Sequence`, 기타 팩트=`""`입니다(동일 EOD[End of Day, 장 마감 시점] 매크로 지표·동일 분 복수 공시·동일 권리락 복수 기업행동·동일 ms 체결 틱의 충돌 차단). 증분 `import`에서 `(CanonicalInstrumentID, FactKind, SourceAvailable, SourceEvent, FactDiscriminator)` 중복을 발견하면 `ErrDuplicateFact`(종료코드 `1`)로 거부한 뒤 성공 시에만 `WriteFileAtomic`으로 교체합니다.
    - *`FactKindPriority` & 월별 지연 오픈*: 동일 `SourceAvailable` 내 우선순위와 정규 소문자 경로명(`partitions/<kind>/<YYYY-MM>.parquet`·`present_kinds`)은 `UniverseStatus(0:"universe_status")` → `CorpAction(1:"corp_action")` → `FXRate(2:"fx_rate")` → `MarkIndex(3:"mark_index")` → `FundingRate(4:"funding_rate")` → `Bar(5:"bar")` → `QuoteL1(6:"quote_l1")` → `TradeTick(7:"trade_tick")` → `BookL2Snapshot(8:"book_l2_snapshot")` → `BookL2Delta(9:"book_l2_delta")` → `Series(10:"series")` → `Disclosure(11:"disclosure")` → `HorizonWatermark(12:"horizon_watermark")` 13종으로 고정합니다. k-way 리더는 현재 월 파티션 소진·닫기 후 다음 월을 여는 **월(`YYYY-MM`) 단위 지연 오픈**을 적용해 단일 시점 동시 오픈 파일 수를 최대 13개로 제한합니다.
  - **`EnvPaper`/`EnvLive` 통합 세그먼트 WAL & `ForensicReplay` (`internal/execution/{wal.go,forensic_reader.go}`, §6.2)**: 온라인 실행은 단일 리듀서 단조 `wal_seq` 순차 로그(`0600`, `crc32c`, torn-tail 복구, 25종 팩트: 시장 12 + `HorizonWatermark` 1 + 실행/제어 12)에 통합 기록합니다. 단일-`Realm`은 `<realm-root>/<env>/<venue>/<account>/wal/realm.wal.jsonl`(회전 `realm.%020d.jsonl`, `%020d`=`base_seq`), 멀티-`Realm`은 `<realm-root>/<env>/coordinator/<group>/wal/group.wal.jsonl`(회전 `group.%020d.jsonl`)을 사용하며 `os.ReadDir` 시 `uint64` 숫자 정렬·`*.tmp` 무시합니다. 비-`"FACT"` 전이·저빈도 시장 팩트(§6.2)만 단일 `Flush + fsync`하고 장중 분봉·호가는 버퍼링합니다. `internal/execution.OpenForensic(dir, baseSnapshotPath string, interner spec.MutableInterner) (runtime.FactSource, error)`은 읽기 전용으로 연속 `wal_seq`(`nextSegment.base_seq == prevSegment.last_wal_seq`, 첫 세그먼트 `base_seq > 0 && baseSnapshotPath == ""` 거부) 순으로 마지막 확정 레코드까지 0-ULP 재현합니다(멀티-`Realm` `"COORD"` 포함은 `ReplayMultiRealmForensic`).
  - **Parquet 13종 팩트 컬럼 인코딩 규약 (Backtest/`Court` 전용)**:
    - 공통 헤더 컬럼: `source_event_us (INT64)`, `source_avail_us (INT64)`, `local_recv_us (INT64)`, `ingest_seq (UINT64)`, `instrument_key (UINT32)`, `flags (UINT16)` (`timeline.Fact.Flags` — `Bar`의 `FactFlagBarVerifiedRaw`/`FactFlagBarHalted`/`FactFlagBarDelisted`/`FactFlagBarVITriggered`/`FactFlagBarSessionNXTPre`/`FactFlagBarSessionNXTAfter` 비트 등 무손실 왕복 보존)을 기록합니다.
    - 스칼라 시장 팩트 7종(`Bar`, `TradeTick`, `QuoteL1`, `FundingRate`, `MarkIndex`, `FXRate`, `UniverseStatus`)은 고정폭 `Int128` 컬럼(`FIXED_LEN_BYTE_ARRAY(16)`, big-endian two's complement)과 `UINT8`/`UINT32`/`UINT64` 컬럼으로 저장하며 메모리 `[6]fixed.Int128` 슬롯에 0-할당 적재합니다:
      - `Bar`: `open`, `high`, `low`, `close`, `volume`, `prev_close`(KRX 조정 기준가)를 `Slot[0..5]`에 적재합니다.
      - `TradeTick`: `price`, `qty`를 `Slot[0..1]`에, `aggressor_side (UINT8: 1=Buy, 2=Sell)`를 `Slot[2]` raw `int64`에, `sequence (UINT64)`(`FactDiscriminator` 정본)를 `Slot[3]` raw `uint64`에 적재합니다.
      - `QuoteL1`: `bid_price`, `bid_qty`, `ask_price`, `ask_qty`를 `Slot[0..3]`에 적재합니다.
      - `FundingRate`: `rate`를 `Slot[0]`에, `settled_cashflow_override`(미사용 `0`)를 `Slot[1]`에 적재합니다.
      - `MarkIndex`: `mark`, `index`, `underlying_ref_close`(Phase 3a 토큰화 베이시스용, 미사용 `0`)를 `Slot[0..2]`에 적재합니다.
      - `FXRate`: `from_asset (BYTE_ARRAY)`, `to_asset (BYTE_ARRAY)`, `rate`(`Slot[0]`)를 저장하고 `manifest.json` `instruments[]`에 합성 통화쌍 키 `{instrument_id: "FX:fx:<From>/<To>", board: "FX"}`로 인턴 등록합니다.
      - `UniverseStatus`: `status (UINT8: timeline.UniverseListed=0, timeline.UniverseHalted=1, timeline.UniverseDelisted=2)`를 `Slot[0]` raw `int64`에 적재합니다.
    - 매크로·지표 시계열 팩트 1종(`Series`): `value (FIXED_LEN_BYTE_ARRAY(16))`에 더해 문자열 메타 컬럼 `series_name (BYTE_ARRAY)`, `unit (UINT8, timeline.MetricUnit 고정 코드표: UnitKRW=1, UnitUSD=2, UnitSHARES=3, UnitBPS=4, UnitRATIO=5, UnitINDEX=6, UnitCOUNT=7)`, `revision_id (BYTE_ARRAY)`를 저장하고 로드 시 `aux *sparseFact`로 복원합니다. 기존 `internal/pit.{MarketBar,SeriesRecord,MetricUnit}`는 `spec`-비의존 Tier 0 타입 **`timeline.BarPayload{Symbol string; Date Date; Open, High, Low, Close, PrevClose, Volume fixed.Int128; Flags uint16}`**, **`timeline.SeriesPayload{Date Date; Series, Symbol string; Unit MetricUnit; Value fixed.Int128; RevisionID string; AvailableTs int64}`**(`ValidateSeriesPayload(p SeriesPayload) error` 및 `ErrInvalidSeriesPayload` 포함), **`timeline.MetricUnit`**(7개 대문자 상수 문자열 `KRW`/`USD`/`SHARES`/`BPS`/`RATIO`/`INDEX`/`COUNT`와 1:1 매핑)으로 이식합니다.
    - 제어 팩트 1종(`HorizonWatermark`): 전용 컬럼 `clock_offset_us (INT64)`를 추가해 메모리 144 B `timeline.Fact` 레이아웃과 1:1 일치시킵니다.
    - 호가창 시장 팩트 2종(`BookL2Snapshot`, `BookL2Delta`): `bids`/`asks`를 Parquet 반복 구조체 `LIST<STRUCT<price: FIXED_LEN_BYTE_ARRAY(16), qty: FIXED_LEN_BYTE_ARRAY(16)>>`(최대 20레벨) + `sequence (UINT64)`로 저장합니다.
    - 구조화 공시·기업행동 시장 팩트 2종(`Disclosure`, `CorpAction`)은 `sub_kind (UINT16)`과 정규 10진 JSON `payload_json (BYTE_ARRAY)`을 저장하며, `Disclosure`는 독립 컬럼 `rcept_no (BYTE_ARRAY)`·`supersedes (BYTE_ARRAY)`를 추가합니다. 고정 `sub_kind` 코드표는 `Disclosure`(`1=TenderOffer`, `2=Rights`, `3=Buyback`, `4=Mezzanine`, `5=Ownership`, `6=Contract`, `7=Governance`, `8=Admin [미구현 예약 코드, codec.DecodeDisclosure/EncodeDisclosure 시 ErrUnsupportedDisclosureFamily fail-closed 반환]`, `9=TenderResult`, `10=Quarantined` — `tender.OfferDoc`·`tender.ResultDoc` 및 전 패밀리 공용 `event.QuarantinedDisclosure` 1:1 매핑) 및 Tier 0 `internal/timeline` 단일 소유 **`type CorpActionKind uint16`**(`101=CashDividend`, `102=StockDividend`, `103=Split`, `104=ReverseSplit`, `105=Spinoff`, `106=CapitalReduction`, `107=RightsEntitlement`, `108=RightsExercise`, `109=Delist`, `110=TenderProRata`, `111=AppraisalLock`, `112=AppraisalSettle`; `encoding.TextMarshaler`/`TextUnmarshaler`는 정규 소문자 snake_case 예 `"cash_dividend"`, `"split"`, `"spinoff"` 사용)으로 고정합니다. `CorpAction`의 `payload_json`은 Tier 0 **`timeline.CorpActionPayload{Kind CorpActionKind; EntitlementInstrumentID string; CashPerShare fixed.Int128; Num, Den int64; TaxBps fixed.Bps; Override *CorpActionAllocationOverride}`**(JSON 키 `kind`, `entitlement_instrument_id`, `cash_per_share`, `num`, `den`, `tax_bps`, 선택 `override`)를 직렬화합니다(`CorpActionAllocationOverride`는 §5.1 정의).
    - **`FactFlagBarVerifiedRaw` 설정 규약**: 비조정 원시 체결가 OHLCV(`binance-kline`, `csv`, `LoadOHLCVCSV`, `NewBarFact` [`BarInput.VerifiedRaw == true`])는 `FactFlagBarVerifiedRaw` 비트를 설정하고, 조정 종가 기반 `yahoo-csv`/`yahoo-fetch`는 비트를 해제(`false`)합니다(`collect` KRX 일봉은 기존 `fchart`+`kis` 원시 검증 규칙을 계승).
    - *(실행·대역외 제어 팩트 12종 `OrderDispatched`, `OrderBroadcastAccepted`, `CancelBroadcastAccepted`, `OrderAck`, `OrderReject`, `OrderFill`, `OrderCancel`, `OrderCancelReject`, `OrderUnknown`, `LiquidationOrADL`, `ExternalOrderSubmitted`, `RiskControlEvent`는 Parquet 스키마에서 제외하고 `internal/execution/wal.go`의 통합 WAL 레코드에 기록하며, `OpenForensic` 로드 시 `aux *sparseFact`로 복원해 `G2` 0-ULP 동치성을 보존합니다.)*
  - Parquet `manifest.json` 필수 필드 및 쓰기/내보내기 API:
    - *메타데이터 & 구조 요약*: `schema_version (2)`, `split ("dev" | "holdout")`, `asset_class`, `bar_interval` (`"1m"|"5m"|"15m"|"1h"|"1d"` 정규 소문자), `created_at_utc`, `holdout_start`/`holdout_end`(`split == "holdout"` 시 필수, `"YYYY-MM-DD"`), `instruments: [{key: uint32, instrument_id: "<venue>:<market_type>:<native_symbol>", board: "<board>"}]`(`spec.InternedInstrument` 3필드 정본, `board` 필수)를 기록합니다. 전략-비의존 구조 요약으로 `present_kinds: []string`(정규 소문자 팩트명), `series_ids: []string`, `disclosure_rcept_nos: []string`(`RceptNo ∪ Supersedes` 정렬 합집합), `disclosure_instrument_keys: []uint32`(`FactDisclosure`가 1건 이상 등장한 정렬 키 집합), `quarantined_disclosures: [{rcept_no, family, unread_fields}]`, `tradable_instrument_keys: []uint32`(`InstrumentKey > 0`, `VenueID ∉ {"FX", "REGIME"}`, `!strings.HasSuffix(NativeSymbol, ".RT")`이면서 `{Bar, QuoteL1, TradeTick, BookL2Snapshot, BookL2Delta, MarkIndex, FundingRate, Disclosure}` 중 1건 이상 등장한 키의 정렬 집합)를 포함합니다.
    - *파티션 목록 & 경로 순회 차단*: `partitions` 배열 각 항목은 `{kind, month, path, sha256, row_count, min_avail_us, max_avail_us}`를 저장합니다. `path`는 매니페스트 디렉터리 기준 상대경로 템플릿 `partitions/<kind>/<YYYY-MM>.parquet`으로 고정하며, `Open`/`OpenHoldout`은 `O_NOFOLLOW`와 함께 `filepath.IsLocal(path)` 및 정규 패턴 `^partitions/[a-z0-9_]+/[0-9]{4}-[0-9]{2}\.parquet$`를 검증해 경로 순회를 차단합니다. `ManifestSHA256`은 온디스크 `manifest.json` 원시 파일 바이트의 SHA-256입니다.
    - `internal/storage/parquet` 스트리밍 쓰기·병합·내보내기 공개 시그니처(`cmd` `no fs_write` 위임용):

      ```go
      var (
          ErrManifestMetaMismatch = errors.New("parquet: incoming metadata does not match existing manifest") // CLI exit 2
          ErrDuplicateFact        = errors.New("parquet: duplicate (instrument, kind, avail_us, event_us, discriminator)") // CLI exit 1
      )
      type WriteMeta struct {
          Split                  string
          AssetClass             spec.AssetClass
          BarInterval            string
          HoldoutStart           string
          HoldoutEnd             string
          Interner               spec.InstrumentInterner
          QuarantinedDisclosures []forward.QuarantinedDisclosureMeta
      }
      func WriteDatasetStream(outDir, manifestPath string, meta WriteMeta, src forward.FactIterator) (forward.ManifestMeta, error)
      func AppendAndMergeStream(outDir, manifestPath string, meta WriteMeta, incoming forward.FactIterator) (forward.ManifestMeta, error)
      type BucketWriter struct { /* (FactKind, YYYY-MM) 월별 외부 병합정렬 청크 스필·k-way 병합 캡슐화 (cmd no fs_write 위임용) */ }
      func NewBucketWriter(outDir, manifestPath string, meta WriteMeta, appendMode bool) (*BucketWriter, error)
      func (w *BucketWriter) Add(f timeline.Fact) error
      func (w *BucketWriter) Commit() (forward.ManifestMeta, error)
      func (w *BucketWriter) Close() error
      func ExportJSONLFile(manifestPath, outPath string, filter forward.RangeFilter) error
      ```

      - `WriteDatasetStream`은 `meta.Interner.Entries()`로 `instruments[]`를 기록하며 `16,384`행 행그룹 `parquet.GenericWriter`로 순차 출력합니다.
      - `AppendAndMergeStream`과 `NewBucketWriter(..., appendMode: true)`는 기존 `manifest.json` 메타(`split`/`asset_class`/`bar_interval`/`holdout_start`/`holdout_end`) 일치를 먼저 검증(불일치 시 `ErrManifestMetaMismatch`, CLI 종료코드 `2`)한 뒤 `spec.NewMutableInternerFrom(existing.Interner)`로 키 공간을 확장·리매핑하고 대상 `(FactKind, YYYY-MM)` 파티션을 2-way 스트리밍 병합합니다(중복 시 `ErrDuplicateFact` → 종료코드 `1`, 성공 시 `WriteFileAtomic` 원자 교체).
      - `NewBucketWriter`는 월별 버킷 내부에서도 메모리 상한 **`maxInMemoryFacts = 262_144`(`~36 MiB` 원시 144 B 기준)** 단위 정렬 런(sorted run)을 `os.MkdirTemp(outDir, ".spill-*")`(동일 파일시스템·`os.TempDir()` 미사용으로 `effect_env` 준수, `Close()`/`defer` 정리, Parquet 리더는 `.spill-*` 무시; 피크 임시 디스크 월별 `~620 MiB` 또는 1.58억 팩트 일괄 적재 시 `~21.2 GiB`)에 스필한 뒤 k-way 스트리밍 외부 병합정렬을 수행해 OOM을 차단합니다. 동적 심볼 입력(`fx-csv`/`universe-status-csv`)은 `spec.MutableInterner`를 전달해 각 `Add(f)` 직전 `Intern`하며, `ExportJSONLFile`은 `Open()` 경로(`split == "dev"` 전용)로 정규 10진 JSONL을 출력합니다.
- **홀드아웃 접근 봉인 (`holdout_mint` + `holdout_read`) & 월별 지연 오픈·분리 캐시**:
  - *접근 경계*: `internal/storage/parquet`는 Tier 2 `internal/forward.FactIteratorFactory`를 구현(`NewFactIteratorFactory()`). `InspectManifest`는 `manifest.json` 메타·`ManifestSHA256`만 반환, `Open`은 `split == "dev"` 전용(`export-jsonl` 포함), `OpenHoldout`은 `split == "holdout"` + 1회성 `token.Consume(manifestSHA256)` 검증. `archcheck`는 `NewHoldoutUnlockToken`을 `holdout_mint`(`["internal/court"]`), `OpenHoldout`·`HoldoutUnlockToken`을 `holdout_read`(`["internal/court", "internal/forward", "internal/storage/parquet"]`)로 분리.
  - *월별 지연 오픈 & 분리 캐시*: `Open`/`OpenHoldout`은 `RangeFilter` 교집합 월 파티션만 계획·현재 월(`YYYY-MM`)만 지연 오픈(런당 최대 13 fd). `(device, inode, size, mtime_ns) -> verified_sha256` 메타 캐시(`O_NOFOLLOW` + `stat`)로 36회 `Court` 중복 스캔 제거. 열린 fd LRU 캐시(`fdCacheCap = min(256, max(64, rlimitNofile / 4))`, `io.NewSectionReader` 공유)로 워커 간 재사용하며 전 항목 참조 중 시 비캐시 `O_NOFOLLOW` fd를 열고 `FactIterator.Close()` 시 즉시 반환(`FactIteratorFactory.Close()` 전체 회수).
- **스트리밍 병합·병렬 상한 & 의존성 핀닝**: 활성 종류별 현재 월 행그룹(`16,384`행)을 k-way 최소 힙으로 병합해 144 B `timeline.Fact` 공급. `Court` P1은 `MutatingFactIterator` 주입, `EquityCurve`는 `eval_return_interval` 경계 샘플링, `Journal`은 스트리밍 소비. 동시 실행 상한 `maxParallelRuns = min(GOMAXPROCS, floor(0.5 * ramBudget / (perRunStreamBytes + perRunOutputBytes)), max(1, floor(fdCacheCap / max(1, activeFactKinds))))`(권장 `GOMEMLIMIT=1800MiB`; 세부 목표 [NFR](#non-functional-requirements)). `github.com/parquet-go/parquet-go v0.24.0`(PR 1a PoC [Item 3](#item-3-pr-1a--tier-034-순수-추가-기반-legacy-v1-무파괴-단위-테스트로-deadcode--test--통과))은 `internal/storage/parquet` 리프 전용([D7](#resolved-design-decisions), §7.2); 검사용 `parangsae export-jsonl` 병행.

### 3. 직교 3계층 시장 스펙, Tier 0 공유 값 타입 & Phase 3a 확장 규칙

기존 6값 `Market` enum과 12개 파일(9개 모듈)의 `default: KRX/KST` 폴백을 전부 삭제하고, 모든 키를 정규 `InstrumentID = (VenueID, MarketType, NativeSymbol)`로 교체합니다. JSON 문자열 및 맵 키 직렬화는 `"<VenueID>:<MarketType>:<NativeSymbol>"`(`encoding.TextMarshaler`/`TextUnmarshaler` 구현, 각 컴포넌트 내 `:` 금지)로 고정합니다.

#### 3.1 핵심 스펙 모델 및 Tier 0 공유 타입 (`internal/spec`)

1. **Tier 0 공유 값 타입·주문 Enum·인터페이스 (`internal/spec/{id.go,order_types.go,correlation.go,rules.go}`)**:
   - `Env` (`EnvBacktest | EnvPaper | EnvLive`), `Realm = (Env, VenueID, AccountID)`(JSON 문자열·맵 키 직렬화용 `encoding.TextMarshaler`/`TextUnmarshaler` 구현, 정규 형식 `"<env>/<venue>/<account>"`, 컴포넌트 내 `/`·빈 값·`.`·`..` 금지; `AccountID`는 대소문자/하이픈 OS 락 우회 및 환경변수 정규화 충돌 차단을 위해 소문자 ASCII 영숫자+밑줄 `^[a-z0-9][a-z0-9_]{0,63}$` 강제), `ReturnInterval` (`"1d"` [세션 종가 기준, 기본] | `"1h"` [24/7 자산군 전용]), `LiquidityPolicy` (`"auto" | "volume_cap" | "etf_lp"`), `BarSession` (`"regular" | "nxt_pre" | "nxt_after"`), 그리고 아래 `CorrelationEnvelope`를 Tier 0 순수 값 타입으로 정의해 Tier 1(`internal/ledger`, `internal/runtime`)과 Tier 3(`internal/execution`)·Tier 4(`internal/venue/*`)가 역의존 없이 공유합니다:

     ```go
     type CorrelationEnvelope struct {
         Realm          Realm        `json:"realm"`
         SleeveID       string       `json:"sleeve_id"`
         InstrumentID   InstrumentID `json:"instrument_id"`
         DecisionTimeUs int64        `json:"decision_time_us"`
         IntentID       string       `json:"intent_id"`
         ClientOrderID  string       `json:"client_order_id"`
         VenueOrderID   string       `json:"venue_order_id"`
         VenueFillID    string       `json:"venue_fill_id,omitempty"`
         JournalEntryID string       `json:"journal_entry_id,omitempty"`
     }
     ```

   - **공유 주문 Enum (`internal/spec/order_types.go`) & 정규 JSON 문자열 인코딩**: Tier 1(`internal/runtime`), Tier 3(`internal/execution`), Tier 4(`internal/venue/{kis,binance,hyperliquid}`)가 Tier DAG 위반 및 Phase 3b `internal/spec` 수정([D9](#resolved-design-decisions)) 없이 공유하도록 아래 Enum과 `spec/markets/*.json`·파사드 공용 정규 JSON 문자열 인코딩을 단일 소유로 고정합니다:
     - `Side`: `SideBuy("buy") | SideSell("sell")`
     - `OrderType`: `OrderMarket("market") | OrderLimit("limit") | OrderStopLimit("stop_limit")`
     - `TimeInForce`: `TIFGTC("gtc")`[Good-Til-Canceled] | `TIFIOC("ioc")` | `TIFFOK("fok")`[Fill-Or-Kill] | `TIFPostOnly("post_only")` | `TIFDay("day")` | `TIFMOO("moo")`[Market-On-Open] | `TIFMOC("moc")`[Market-On-Close]
     - `MarginMode`: `MarginCashOnly("cash_only") | MarginCross("cross") | MarginIsolated("isolated")` (현물·KRX·US `listings.json`은 `"cash_only"` 지정)
     - `ProtocolClass`: `OrderBookProtocol("order_book") | OnChainCLOBProtocol("onchain_clob")`
     - `SettlementCycle`: `SettlementT0("T+0") | SettlementT1("T+1") | SettlementT2("T+2") | SettlementSingleSlotFinal("single_slot_final")`
     - `OrderState`: `StateNone | StateDispatching | StateSigned | StateCancelSigned | StateSubmitted | StateAcked | StatePartialFill | StateFilled | StateCancelPending | StateCanceled | StateRejected | StateUnknownSubmit | StateUnknownCancel` (13개 상수 사전 동결, JSON은 PascalCase 문자열 예 `"StateAcked"` 직렬화; `OrderBookProtocol`은 `StateSigned`/`StateCancelSigned`/`StateSubmitted` 거부, `OnChainCLOBProtocol`은 `StateDispatching` 거부)
   - `InstrumentInterner` & `MutableInterner`: 읽기 전용 `InstrumentInterner`(`InstrumentByKey(key uint32) (InstrumentID, bool)`, `KeyFor(id InstrumentID) (uint32, bool)`, `BoardFor(id InstrumentID) (Board, bool)`[동적 KRX `KOSPI`/`KOSDAQ`/`ETF` 템플릿 해석용], `Entries() []InternedInstrument` (``type InternedInstrument struct { Key uint32 `json:"key"`; ID InstrumentID `json:"instrument_id"`; Board Board `json:"board"` }``, `Key` 오름차순 반환 — `manifest.json`·`snapshot.json` 직렬화 및 증분 병합 복제용))로 144 B `timeline.Fact`의 `InstrumentKey uint32`와 `InstrumentID`·`Board`를 전 계층에서 일관 변환합니다. **`key == 0`은 비-종목 팩트(매크로 `Series`·`HorizonWatermark`) 전용으로 예약하며 `Intern`은 항상 `1`부터 단조 할당합니다.** 온라인 장중 공시(`selects_by_filings == true`) 등 동적 종목 발견과 `OpenForensic`/Step 1 재기동 복구를 위해 쓰기 확장 인터페이스 **`type MutableInterner interface { InstrumentInterner; Intern(id InstrumentID, board Board) uint32 }`** 및 생성자 **`NewMutableInternerFrom(base InstrumentInterner) MutableInterner`**(기존 키 보존·신규 `max(key)+1` 할당)를 함께 정의하며, 단일 스레드 리듀서(`reducer_live.go`) 및 `OpenForensic`/증분 `import` 리더만 `Intern`을 호출해 스레드 경합 없이 결정론적 키를 부여합니다. 비거래 합성 네임스페이스 상수로 환율용 `VenueIDFX = "FX"`/`MarketTypeFX = "fx"`와 `internal/signal.NewRegime4Axis` 출력용 `VenueIDRegime = "REGIME"`/`MarketTypeRegime = "regime"`을 `internal/spec/id.go`에 명시 등록합니다.
   - **확장 훅 인터페이스 및 Phase 1 동결 문맥 구조체 (`internal/spec/rules.go`, Phase 1 정의 및 기본 구현 주입 → Phase 3a `courtSourceDirs` 무변경)**:

     ```go
     type MarginContext struct {
         Realm          Realm
         Venue          VenueSpec
         Listing        ListingSpec
         MarginMode     MarginMode   // MarginCashOnly | MarginCross | MarginIsolated
         AccountEquity  fixed.Int128 // NAV(순자산가치) 보고·MTM 킬스위치용(격리 포지션 비소구 max(0, IsolatedLocked+Unrealized) 합산)
         CrossEquity    fixed.Int128 // MarginCross 지급여력·FreeMargin 전용(격리 포지션 담보·미실현손익 완전 제외)
         PositionQty    fixed.Int128 // signed (>0 long, <0 short)
         OrderDeltaQty  fixed.Int128 // signed proposed delta
         MarkPrice      fixed.Int128
         IsolatedLocked fixed.Int128 // MarginIsolated 시 해당 종목 격리 담보
         BorrowPayable  fixed.Int128
         ShortLiability fixed.Int128
     }

     type PreTradeContext struct {
         Realm                       Realm
         Instrument                  InstrumentSpec
         Venue                       VenueSpec
         Listing                     ListingSpec
         AvailUs                     int64
         Side                        Side
         ReduceOnly                  bool
         OrderQty                    fixed.Int128
         MarkPrice                   fixed.Int128
         IndexPrice                  fixed.Int128
         UnderlyingRefClose          fixed.Int128 // 미사용 시 0
         AccountEquity               fixed.Int128
         CurrentPositionQty          fixed.Int128
         OtherPositionsGrossNotional fixed.Int128 // 동일 Realm·UnderlyingReferenceCalendar 공유 타 종목들의 Σ(|pos_j| × mark_j) (AccountBaseCurrency 환산)
     }

     type PositionRiskContext struct {
         Realm                       Realm
         Instrument                  InstrumentSpec
         Venue                       VenueSpec
         Listing                     ListingSpec
         AvailUs                     int64
         MarkPrice                   fixed.Int128
         IndexPrice                  fixed.Int128
         UnderlyingRefClose          fixed.Int128
         AccountEquity               fixed.Int128
         CurrentPositionQty          fixed.Int128
         OtherPositionsGrossNotional fixed.Int128 // 동일 Realm·UnderlyingReferenceCalendar 공유 타 종목들의 Σ(|pos_j| × mark_j) (AccountBaseCurrency 환산)
     }

     type MarginRule interface {
         InitialMargin(ctx MarginContext) (fixed.Int128, error)
         MaintenanceMargin(ctx MarginContext) (fixed.Int128, error)
     }

     type PreTradeRiskRule interface {
         CheckEntry(ctx PreTradeContext) error // nil=허용, non-nil=사전 진입 차단
     }

     type PositionRiskRule interface { // 선택 훅(Phase 1 기본 nil): 배리어 시점 보유 포지션 허용 최대 절댓값 수량 반환(초과 시 런타임이 ReduceOnly 축소 주문 방출)
         MaxPositionAbsQty(ctx PositionRiskContext) (limit *fixed.Int128, err error)
     }

     type AssetSpecProvider interface {
         MarginRules() map[VenueID]MarginRule // 거래소별 마진 규칙 오버라이드(미등록 VenueID는 internal/ledger 기본 규칙 사용 → 멀티거래소 헤지 지원)
         PreTradeRiskRules() []PreTradeRiskRule
         PositionRiskRules() []PositionRiskRule
         ValidateRunConfig(barInterval string, fillDelayBars int) error // 실행 사전 검증 훅(Phase 1 기본 nil, CombineAssetSpecProviders 순차 호출)
         AssetSpecCodeSHA256() string // 활성 형제 패키지 없음: ""; 1개 이상: 경로 오름차순 "<pkg_path> <sha256>\n" 결합의 소문자 64-hex SHA-256
     }

     // Phase 3a 독립 형제 패키지(internal/hlmargin, internal/tokenizedspec)를 단일 AssetSpecProvider로 합성(동일 VenueID MarginRule 충돌 시 에러)
     func CombineAssetSpecProviders(providers ...AssetSpecProvider) (AssetSpecProvider, error)
     ```

2. **직교 3계층 스펙 JSON 루트 스키마 및 Go 구조체 (`spec/markets/{venues,instruments,listings}.json`, `DisallowUnknownFields()`)**:
   - 각 JSON 파일은 최상위 래퍼 객체 `{"schema_version": 2, "venues": [...]}` / `{"schema_version": 2, "instruments": [...]}` / `{"schema_version": 2, "listings": [...]}`를 사용하며, 모든 `InstrumentID` 필드는 정규 문자열 `"<VenueID>:<MarketType>:<NativeSymbol>"`으로 직렬화합니다(`TimeInForce`/`MarginMode`/`ProtocolClass`는 위 정규 소문자, 기간 필드는 Go `time.ParseDuration` 문자열).

     ```go
     type EndpointSpec struct { Scheme string `json:"scheme"`; Host string `json:"host"`; Path string `json:"path"` }
     type RolloverRule struct { Timezone string `json:"timezone"`; Hour int `json:"hour"`; Minute int `json:"minute"` }
     type TickBand struct { MinPrice fixed.Int128 `json:"min_price"`; TickSize fixed.Int128 `json:"tick_size"` }
     type MarginTier struct {
         MaxNotional       fixed.Int128 `json:"max_notional"`
         IMRBps            fixed.Bps    `json:"imr_bps"`
         MMRBps            fixed.Bps    `json:"mmr_bps"`
         IMDeduction       fixed.Int128 `json:"im_deduction,omitempty"`
         MaintenanceAmount fixed.Int128 `json:"maintenance_amount"`
         MaxLeverage       fixed.Int128 `json:"max_leverage"`
     }
     type InstrumentSpec struct {
         InstrumentID     InstrumentID     `json:"instrument_id"` // 동적 KRX 템플릿만 NativeSymbol=="*" 허용
         Board            Board            `json:"board"`         // KOSPI|KOSDAQ|ETF|SPOT|PERP|US|FX
         AssetClass       AssetClass       `json:"asset_class"`   // KRX_EQUITY|CRYPTO_SPOT_PERP|TOKENIZED_EQUITY|US_EQUITY
         UnderlyingCode     string                    `json:"underlying_code"`
         AllowFractionalQty bool                      `json:"allow_fractional_qty"`
         CorpActions        []timeline.CorpActionKind `json:"corp_actions"`
         BaseCurrency       AssetID                   `json:"base_currency"`
     }
     type VenueSpec struct {
         VenueID                      VenueID                    `json:"venue_id"`
         ProtocolClass                ProtocolClass              `json:"protocol_class"`
         SettlementCycle              SettlementCycle            `json:"settlement_cycle"`
         DefaultFeeAsset              AssetID                    `json:"default_fee_asset"` // "" 시 상장별 MarginAsset(perp) 또는 QuoteAsset(비-perp) 상속
         AllowThirdPartyFeeAsset      bool                       `json:"allow_third_party_fee_asset"`
         AccountBaseCurrency          AssetID                    `json:"account_base_currency"`
         MarginCollateralHaircutBps   map[AssetID]fixed.Bps      `json:"margin_collateral_haircut_bps"`
         MarketOrderReserveBufferBps  fixed.Bps                  `json:"market_order_reserve_buffer_bps"` // 온라인 OrderMarket/TIFMOO 매수 예약 버퍼(KRX 상한가 3000, Crypto/US 500)
         MaxFXStalenessDuration       string                     `json:"max_fx_staleness_duration"`
         MaxFXStalenessSessions     int                        `json:"max_fx_staleness_sessions"`
         MaxFeedSilence             string                     `json:"max_feed_silence"`
         MaxMarkJumpBps             fixed.Bps                  `json:"max_mark_jump_bps"`
         ExecutionCalendar          string                     `json:"execution_calendar"`
         RolloverRule               RolloverRule               `json:"rollover_rule"`
         AllowedTIFs                []TimeInForce              `json:"allowed_tifs"`
         RiskFreeRateBpsByCurrency  map[AssetID]fixed.Bps      `json:"risk_free_rate_bps_by_currency"`
         AllowedEndpointsByEnv        map[Env][]EndpointSpec     `json:"allowed_endpoints_by_env"`
         ReadOrAuthPostEndpointsByEnv map[Env][]EndpointSpec     `json:"read_or_auth_post_endpoints_by_env"`
     }
     type ListingSpec struct {
         InstrumentID                  InstrumentID    `json:"instrument_id"`
         Board                         Board           `json:"board"`
         EffectiveFrom                 string          `json:"effective_from"`
         EffectiveTo                   string          `json:"effective_to"` // ""는 +∞
         TickTable                     []TickBand      `json:"tick_table"`
         LotStep                       fixed.Int128    `json:"lot_step"`
         MinNotional                   fixed.Int128    `json:"min_notional"`
         QuoteAsset                    AssetID         `json:"quote_asset"`
         MarginAsset                   AssetID         `json:"margin_asset"`
         MarginMode                    MarginMode      `json:"margin_mode"`
         MakerFeeBps                   fixed.Bps       `json:"maker_fee_bps"`
         TakerFeeBps                   fixed.Bps       `json:"taker_fee_bps"`
         SlippageBps                   fixed.Bps       `json:"slippage_bps"`
         NXTSlippageExtraBps           fixed.Bps       `json:"nxt_slippage_extra_bps"`
         SellTaxSchedule               string          `json:"sell_tax_schedule"` // none|krx_equity_statutory|fixed
         SellTaxBps                    fixed.Bps       `json:"sell_tax_bps"`
         DividendWithholdingTaxBps     fixed.Bps       `json:"dividend_withholding_tax_bps"` // 기본 0(과세 시뮬레이션 시 명시 예 1540)
         AllowShort                    bool            `json:"allow_short"`
         ShortInitialMarginBps         fixed.Bps       `json:"short_initial_margin_bps"`         // KRX 기본 5000
         ShortMaintenanceCollateralBps fixed.SignedBps `json:"short_maintenance_collateral_bps"` // >= 10000, KRX 10500–14000
         ShortMaturityDays             int             `json:"short_maturity_days"`              // [1, 365], KRX 90
         DefaultBorrowFeeBps           fixed.Bps       `json:"default_borrow_fee_bps"`
         FundingIntervalDuration       string          `json:"funding_interval_duration"`
         MarkOracleSource              string          `json:"mark_oracle_source"`
         MaxMarkStalenessDuration      string          `json:"max_mark_staleness_duration"`
         MaxMarkStalenessSessions      int             `json:"max_mark_staleness_sessions"` // 기본 2
         MarginTiers                   []MarginTier    `json:"margin_tiers"`                // IMR(개시증거금률) >= MMR(유지증거금률); 금액은 이하 IM(개시증거금)/MM(유지증거금)
         CollateralHaircutBps          fixed.Bps       `json:"collateral_haircut_bps"`
         ExecutionCalendar             string          `json:"execution_calendar,omitempty"` // 비공백 시 VenueSpec.ExecutionCalendar 오버라이드, 공백 시 VenueSpec 상속
         UnderlyingReferenceCalendar   string          `json:"underlying_reference_calendar"`
     }
     ```

   - *핵심 검증 불변식 & `spec.HaircutOrDefault`*: `US_EQUITY`는 예제·`beta_audit`·개발 전용으로 `--track=alpha` 홀드아웃 해제를 종료코드 `2`로 거부합니다. `internal/spec/venue.go`는 공용 헬퍼 `func HaircutOrDefault(haircuts map[AssetID]fixed.Bps, asset AssetID) fixed.Bps`를 제공해 맵에 키가 없는 **모든** 자산에 일괄 `fixed.BpsFull`(`10000`, 담보 인정률 0% → `CrossEquity` 제외, `AccountEquity` NAV만 반영)을 반환하며, 담보 적격 현금·스테이블코인(`KRW`, `USDT`, `USD`, `USDC`)은 `spec/markets/venues.json`의 `margin_collateral_haircut_bps`에 명시적 `0`으로 등록합니다. `AllowedEndpointsByEnv`는 `(Scheme, Host)` 포트 포함 정확 일치 + `Path` 접두사 허용을, `ReadOrAuthPostEndpointsByEnv`는 `(Scheme, Host, Path)` 완전 일치(쿼리·`..` 순회 금지)를 강제합니다. 무기한선물은 선형(`MarginAsset == QuoteAsset`)만 허용하며 `MarginIsolated` 상장은 정적 `VenueSpec.DefaultFeeAsset == "" || VenueSpec.DefaultFeeAsset == ListingSpec.MarginAsset`을 강제합니다.

3. **거래 캘린더 인터페이스 (`spec.Calendar`) 및 KRX EOD·NYSE DST/조기 폐장 규약**: `DateFromKSTMicros` 등 전역 KST 헬퍼를 `internal/spec` 내부로 봉인하고, `spec.KRXEOD1800OffsetMicros int64 = 9 * 3600 * 1_000_000`(기준점 **`SessionOpenMicros(d)` [`09:00 KST`] + 9h = `18:00 KST`**, `DayStartMicros(d)` 기준 아님; 기존 `streamjsonl.EOD1800OffsetMicros` 이식) 및 `spec.CalendarByName("KRX"|"NYSE"|"24x7") (Calendar, error)`를 제공합니다. `calendar_nyse.go`와 `RolloverRule`의 `America/New_York` 변환은 OS `/usr/share/zoneinfo`에 의존하지 않는 **순수 결정론적 US DST 산술**(1987–2006 및 2007+ 규칙; `CGO_ENABLED=0`·`clock_wall.go` 호환)을 사용하며, `SessionCloseMicros(d)`는 공식 NYSE 13:00 ET 조기 폐장일 테이블(추수감사절 익일, 크리스마스 이브, 7/3 독립기념일 전 거래일)을 포함합니다:

   ```go
   type Calendar interface {
       Name() string
       Is24x7() bool // "24x7" true, "KRX"|"NYSE" false
       TradingDateAt(utcMicros int64) timeline.Date
       DayStartMicros(d timeline.Date) int64
       SessionOpenMicros(d timeline.Date) int64
       SessionCloseMicros(d timeline.Date) int64
       IsTradingDay(d timeline.Date) bool
       AddTradingDays(d timeline.Date, n int) timeline.Date
       PrevOrSameTradingDay(d timeline.Date) timeline.Date
       NextOrSameTradingDay(d timeline.Date) timeline.Date
       ExRightsDate(recordDate timeline.Date) timeline.Date
   }
   ```

#### 3.2 레지스트리, 기본 스펙 수치, 동적 KRX 템플릿, 라이브 대사 및 Phase 3a 형제 확장 규칙

- **온디스크 `--spec-dir` 레이아웃, `*spec.Registry` 공개 API & JSON 무결성 규약 (기본 경로: `spec/markets`)**: `internal/spec/registry.go`는 `venues.json`, `instruments.json`, `listings.json`을 `DisallowUnknownFields()`로 로드하며 아래 공개 API와 센티넬 에러를 제공합니다. `EffectiveFrom`/`EffectiveTo`(RFC 3339 UTC, `""`는 $+\infty$) 역전·겹침 또는 불변 속성(`VenueID`, `MarketType`, `Board`, `QuoteAsset`, `MarginAsset`, `AssetClass`, `UnderlyingCode`) 변경은 로드 시 fail-closed 거부합니다.

  ```go
  var (
      ErrUnknownVenue      = errors.New("spec: unknown venue")
      ErrUnknownInstrument = errors.New("spec: unknown instrument")
      ErrNoActiveListing   = errors.New("spec: no active listing at timestamp")
      ErrBoardRequired     = errors.New("spec: board required for dynamic KRX template")
  )
  func LoadRegistry(specDir string) (*Registry, error)
  func LoadRegistryFS(fsys fs.FS) (*Registry, error) // fsys 루트에 {venues,instruments,listings}.json 존재 필수(parangsae.go는 fs.Sub(embeddedMarketsFS, "spec/markets") 전달)
  func NewRegistry(venues []VenueSpec, instruments []InstrumentSpec, listings []ListingSpec) (*Registry, error)
  func (r *Registry) Venue(id VenueID) (VenueSpec, error)
  func (r *Registry) Instrument(id InstrumentID, board Board) (InstrumentSpec, error)
  func (r *Registry) ListingAt(id InstrumentID, board Board, availUs int64) (ListingSpec, error)
  func (r *Registry) ListingsInRange(id InstrumentID, board Board, fromUs, toUs int64) ([]ListingSpec, error)
  ```

  | 거래소 (`VenueID`) | 마켓/보드 기본 수수료·슬리피지 (`Maker`/`Taker`/`Slip` bps, 정수 `fixed.Bps`) | 기본 무위험금리(`RF` bps) · 신선도/워치독 | `AllowedEndpointsByEnv` (`EnvPaper` / `EnvLive`) |
  | :--- | :--- | :--- | :--- |
  | `KRX` (KIS 어댑터; `Realm` 정본 `VenueID="KRX"`) | `equity`/`etf`: `2 / 2 / 10` (`NXT` extra `5`, `krx_equity_statutory` / ETF `none`, `legacy (v1)` `DefaultKRXSchedule` 일치) | `KRW: 300`; Mark `2 sessions` (일봉, 주말·연휴 제외), FX `2 sessions`, Feed `30s`, Jump `1500 bps` | Paper: `https://openapivts.koreainvestment.com:29443` / Live: `https://openapi.koreainvestment.com:9443` (`ReadOrAuthPost`: Paper·Live 양측 `/oauth2/tokenP`) |
  | `BINANCE` | `spot`: `10 / 10 / 5`; `perp`: `2 / 5 / 5` (`FundingInterval: 8h`, 기본 `MarginTiers` IMR `1000`/MMR `500`/MaxLeverage `10`) | `USDT: 0`, `USD: 400`; 라이브 WS Mark `2m`·FX `5m`(백테스트/`Court` 24/7 상한은 `max(설정값, 2 × bar_interval)`), Feed `15s`, Jump `500 bps` | Paper: `https://testnet.binance.vision`, `wss://stream.testnet.binance.vision/ws`, `wss://ws-api.testnet.binance.vision/ws-api/v3`, `https://testnet.binancefuture.com`, `wss://stream.binancefuture.com/ws` / Live: `https://api.binance.com`, `wss://stream.binance.com:9443/ws`, `wss://ws-api.binance.com:443/ws-api/v3`, `https://fapi.binance.com`, `wss://fstream.binance.com/ws` |
  | `US` (예제·개발 전용) | `equity` (`AAPL`/`MSFT`/`DEMO`): `1 / 1 / 5` (`SellTax: none`) | `USD: 400`; Mark `2 sessions`, FX `2 sessions` | 백테스트 전용 (빈 허용목록) |
  | `HYPERLIQUID` (Phase 3a/3b) | `perp` (크립토 `MarginCross`, 토큰화 HIP-3[Hyperliquid Improvement Proposal 3, 빌더 배포 무기한선물 마켓] `MarginIsolated`): `1 / 5 / 5` (리서치 기본 정수 가정, `ReconcileLiveSpecs`·실거래 수수료 티어 검증 대상; `FundingInterval: 1h`) | `USDC: 0`; 라이브 WS Mark `1m`·FX `5m`(백테스트/`Court` 24/7 상한은 `max(설정값, 2 × bar_interval)`), Feed `15s`, Jump `500 bps` | Paper: `https://api.hyperliquid-testnet.xyz`, `wss://api.hyperliquid-testnet.xyz/ws` / Live: `https://api.hyperliquid.xyz`, `wss://api.hyperliquid.xyz/ws` (`ReadOrAuthPost`: Paper·Live 양측 `/info`) |

  - **거래소별 정본 `AllowedTIFs` & `RolloverRule` (`venues.json`)**: `KRX`=`["day","ioc","fok","moo","moc"]` / `Asia/Seoul 00:00`, `BINANCE`=`["gtc","ioc","fok","post_only"]` / `UTC 00:00`, `US`=`["day","gtc","ioc","fok","moo","moc"]` / `America/New_York 00:00`, `HYPERLIQUID`=`["gtc","ioc","post_only"]` / `UTC 00:00`.

- **Zero-Default Fail-Closed, 비거래 합성 네임스페이스(`"FX"`/`"REGIME"`) & 동적 KRX 종목 해석**: 미등록 `VenueID`·`MarketType`·`Board`나 누락된 필수 필드는 기본값으로 채우지 않고 즉시 에러를 반환합니다. 단, 아래 두 예외 경로만 명시적으로 허용합니다:
  - *시세·시그널 전용 합성 네임스페이스*: `FXRate` 팩트가 사용하는 `{VenueID: "FX", MarketType: "fx", Board: "FX", NativeSymbol: "<From>/<To>"}`와 `internal/signal.NewRegime4Axis`가 사용하는 `{VenueID: "REGIME", MarketType: "regime", NativeSymbol: "VOL"|...}`는 거래 가능 상품(`VenueSpec`/`ListingSpec`)이 아닌 전용 인턴 네임스페이스로 취급하며 주문 제출 대상에서 제외합니다.
  - *동적 KRX 상장·상폐 종목 템플릿 & 파생 신주인수권(`.RT`) 스펙 합성*: OpenDART 공시로 동적 수집되는 수백 개 KRX 종목(`tender`·`rights`·`buyback_cliff`·`dividend_carry`·`cb_refix` 및 보류 `nxt_post_disclosure`)을 위해 `instruments.json`/`listings.json`에 명시적 템플릿 `(VenueID="KRX", MarketType="equity"|"etf", Board="KOSPI"|"KOSDAQ"|"ETF", NativeSymbol="*")`을 허용합니다. `NativeSymbol`이 6자리 대문자 영숫자(`^[0-9A-Z]{6}$`, `opendart.ValidateKRXSymbol` 규약과 동일)이고 `Board`가 `InstrumentInterner.BoardFor(id)`(또는 OpenDART/시장맵·CLI `--board`)로 명시 지정된 경우에만 해당 템플릿에서 구체 스펙을 합성합니다. 아울러 `107 RightsEntitlement`·`108 RightsExercise`의 파생 신주인수권 증서(`NativeSymbol`이 `".RT"`로 끝나는 종목, 예: `"247540.RT"`, `"UND001.RT"`, `"AAPL.RT"`)는 `baseSym = strings.TrimSuffix(NativeSymbol, ".RT")`가 정적 `instruments.json` 또는 동적 KRX 6자리 템플릿의 유효한 `equity`/`etf` 기초자산으로 해석될 때에 한해 기초자산의 `VenueID`/`MarketType`/`QuoteAsset`/`Board`/`SettlementCycle`/`TickTable`을 계승한 읽기 전용 스펙(`BaseCurrency = AssetID(id.NativeSymbol)`, `MarginMode = MarginCashOnly`, `AllowShort = false`)을 결정론적으로 합성합니다. 기초자산이 미등록이거나 `Board`가 미지정인 비-KRX·비-템플릿 종목은 `spec.ErrUnknownInstrument`로 fail-closed 거부합니다.
  - *KRX 시장 규칙·바 위생 API (`internal/spec/krx_rules.go`)*: 삭제되는 `internal/instrument`·`internal/pit`의 KRX 규칙을 단일 Tier 0 파일 `internal/spec/krx_rules.go`로 통합합니다. PR 1a에서는 `type ExRightsRequest struct { PrevClose, IssuePrice fixed.Int128; Num, Den int64; Board Board; ExDate timeline.Date }`와 `KRXTickSize(px fixed.Int128, board Board, dt timeline.Date) fixed.Int128`, `IsOnKRXTickGrid(px fixed.Int128, board Board, dt timeline.Date) bool`, `KRXPriceLimitBps(dt timeline.Date) fixed.Bps`, `KRXExRightsBasePrice(req ExRightsRequest) (fixed.Int128, bool)`, `KRXSellTaxBps(board Board, dt timeline.Date) fixed.Bps`(`fixed.MustBps` 사용)를 추가하고, PR 1b(Item 4에서 `timeline.BarPayload` 생성 후)에서 **`type BarHygiene uint8`**(11개 상수: `HygieneOK`, `HygieneZeroPrice`, `HygieneOHLCOrder`, `HygieneOffTickGrid`, `HygieneNegativeVolume`, `HygieneZeroVolume`, `HygieneHalted`, `HygieneDelisted`, `HygieneVITriggered`, `HygieneUnverifiedRaw`, `HygieneLimitLock`), **`CheckKRXBarHygiene(bar timeline.BarPayload, board Board, isBuy bool) BarHygiene`**, `CheckKRXClosingAuctionLock(bar timeline.BarPayload, board Board, isBuy bool) bool`을 추가합니다(`internal/runtime/venue_mechanics.go`, `cmd/parangsae/reconcile*.go` 및 테스트 공용).
- **온라인 기동 스펙 대사 (`ReconcileLiveSpecs` — Phase 2a `internal/execution/spec_reconcile.go`)**: `EnvPaper`/`EnvLive` 기동 시 `FetchVenueMeta` 반환값 `VenueMetaSnapshot{Listings, Tradable}`과 로컬 활성 `ListingSpec`을 아래 매트릭스에 따라 비교하며(로컬 백테스트 전용 `SlippageBps`·`SellTaxSchedule`·`EffectiveFrom`/`EffectiveTo` 제외), 활성 유니버스 종목 중 `!snap.Tradable[id]`이거나 스펙 불일치가 1건이라도 있으면 종료코드 `2`로 기동을 거부합니다(`selects_by_filings == true` 동적 공시 전략은 기동 시 `JudgedTemplateFloors`의 모든 키를 로컬 `listings.json` 허용 KRX 템플릿과 대조하고, 장중 최초 등장 동적 종목은 `PRE_SUBMIT` 직전 `JudgedTemplateFloors["<VenueID>:<MarketType>:<Board>:*"]` 존재 확인 + 세션당 1회 캐시된 `FetchVenueMeta(ctx, []InstrumentID{id})`·`ReconcileLiveSpecs` 대사를 수행해 미심사 보드·거래정지·보드/호가 불일치 시 `PRE_SUBMIT` 없이 `FactOrderReject(reason_code="spec_reconcile_failed")`로 차단):

  | 거래소 × 마켓 | `FetchVenueMeta` 소스 API | `ReconcileLiveSpecs` 필수 일치 항목 |
  | :--- | :--- | :--- |
  | `KRX:equity` / `KRX:etf` | KIS 종목마스터/시세 정보 | `Board`, `TickTable`(KRX 가격대별 계단식 테이블), `LotStep` (`1`), 상장 상태(`Listed` 여부) |
  | `BINANCE:spot` | `GET /api/v3/exchangeInfo` | `QuoteAsset`, `TickTable[0].TickSize`(`PRICE_FILTER`), `LotStep`(`LOT_SIZE`), `MinNotional`(`NOTIONAL`), 거래 가능 상태(`TRADING`) |
  | `BINANCE:perp` | `GET /fapi/v1/exchangeInfo` + `leverageBracket` | `QuoteAsset`, `MarginAsset`, `TickTable[0].TickSize`, `LotStep`, `MinNotional`, `MarginTiers`(각 브래킷 `max_notional`, `max_leverage`, 도출 `imr_bps = ceil(10000 / initialLeverage)`, `mmr_bps`, `maintenance_amount`) |
  | `HYPERLIQUID:perp` | `POST /info` (`meta` / HIP-3 `perpDexs` + `metaAndAssetCtxs`) | `QuoteAsset`/`MarginAsset`(`USDC`), `MarginMode`(`MarginCross` vs HIP-3 `MarginIsolated`), `LotStep`(`szDecimals`), `szDecimals` 도출 5-유효숫자 `TickTable`(10의 거듭제곱 구간별 `MinPrice = 10^k`, `TickSize = max(10^{-(6-szDecimals)}, 10^{k-4})`; `VenueMechanics` 공용), `MarginTiers`(`maxLeverage` 및 HIP-3 티어 `imr_bps`/`mmr_bps`) |

- **Phase 3a 형제 Tier 0 확장 패키지 (`internal/tokenizedspec` & `internal/hlmargin`)**:
  - `internal/spec` 하위가 아닌 형제 패키지로 분리해 `code_version_test.go`의 `filepath.WalkDir("internal/spec")`에 포함되지 않게 함으로써 Phase 1–2 KRX/크립토 `court_code_version`을 보존합니다([D9](#resolved-design-decisions), [D10](#resolved-design-decisions)).
  - **`internal/tokenizedspec`** (합성/CEX 토큰화 주식 무기한선물):
    - *생성자 & 공통 전제*: `tokenizedspec.NewProvider(cfg Config) (spec.AssetSpecProvider, error)`로 `Config{MaxOracleDivergenceBps fixed.Bps; PreCloseRampSteps []RampStep}`(`RampStep{MinutesBeforeClose int; MaxLeverageBps, MaxGrossNotionalBps fixed.SignedBps}` — 비음수 `>= 0` 검증, `5x[50000] → 2x[20000] → 1x[10000] → 0` 지원)를 주입해 Phase 1 `registry.go`의 `DisallowUnknownFields()`를 무변경 유지합니다. `CheckEntry`와 `MaxPositionAbsQty` 모두 `ctx.Listing.QuoteAsset != ctx.Venue.AccountBaseCurrency`이면 이종통화 혼산 방지를 위해 에러를 반환하며, `CheckEntry`는 `ctx.ReduceOnly == true`면 항상 허용합니다(`TokenizedBasis = MarkPrice - UnderlyingRefClose`, `MarkIndex` 슬롯 2).
    - *`MaxPositionAbsQty` (`PositionRiskRule`)*: `equity = max(0, ctx.AccountEquity)`(`equity == 0`이면 `0` 반환)로 0 하한 클램프합니다. 기초자산 `UnderlyingClosed` 휴장 구간에는 최종 램프의 `MaxGrossNotionalBps == 0`이면 `0`, 그 외에는 `nil`(미개입)을 반환합니다. 폐장 전 `RampStep` 구간 진입 시 `levCapQty = equity × MaxLeverageBps / (10000 × MarkPrice)`와 `grossCap = equity × MaxGrossNotionalBps / 10000`을 평가해 `portfolioGross = ctx.OtherPositionsGrossNotional + |ctx.CurrentPositionQty| × ctx.MarkPrice > grossCap`이면 `grossCapQty = |ctx.CurrentPositionQty| × grossCap / portfolioGross`로 `targetMaxAbsQty = floor_lotStep(min(levCapQty, grossCapQty))`를, `portfolioGross <= grossCap`이면 `targetMaxAbsQty = floor_lotStep(levCapQty)`를 반환해 런타임 배리어가 유효 `LotStep` 배수 `ReduceOnly` 축소 주문을 방출하도록 합니다.
    - *`CheckEntry` 3대 진입 가드*:
      - *휴장 차단*: `UnderlyingReferenceCalendar`에서 `!cal.IsTradingDay(d)` 또는 `ctx.AvailUs < cal.SessionOpenMicros(d) || ctx.AvailUs >= cal.SessionCloseMicros(d)`이면 `SessionPhase = UnderlyingClosed`로 차단합니다.
      - *사전 디리스킹 램프*: 폐장 전 잔여 시간 `<= step.MinutesBeforeClose`인 가장 엄격한 `RampStep`을 적용해 `|ctx.CurrentPositionQty + signedOrderQty| × ctx.MarkPrice > ctx.AccountEquity × step.MaxLeverageBps / 10000` 또는 `(ctx.OtherPositionsGrossNotional + |ctx.CurrentPositionQty + signedOrderQty| × ctx.MarkPrice) > ctx.AccountEquity × step.MaxGrossNotionalBps / 10000`이면 차단합니다(`MaxGrossNotionalBps == 0` 최종 램프는 `AssetSpecProvider.ValidateRunConfig(barInterval, fillDelayBars)` 훅에서 `MinutesBeforeClose >= (FillDelayBars + 1) × bar_interval`을 강제).
      - *오라클 괴리 가드*: `ctx.UnderlyingRefClose <= 0`이면 즉시 차단하며, 양수일 때 `|ctx.MarkPrice - ctx.UnderlyingRefClose| / ctx.UnderlyingRefClose > cfg.MaxOracleDivergenceBps / 10000`이면 차단합니다.
  - **`internal/hlmargin`** (Hyperliquid L1 마진 규칙): `spec.MarginRule` 및 `hlmargin.NewProvider() spec.AssetSpecProvider`(`MarginRules()`에 `"HYPERLIQUID"` 키만 등록해 Binance 등 타 거래소 마진 규칙에 간섭하지 않음)를 구현합니다(토큰화 주식 전략에서는 `tok, err := tokenizedspec.NewProvider(cfg)` 오류 검증 후 `spec.CombineAssetSpecProviders(hlmargin.NewProvider(), tok)`로 단일 `AssetSpecProvider` 합성).
    - *`MarginCross`*: `ListingSpec.MarginTiers`에서 `N = |PositionQty + OrderDeltaQty| × MarkPrice`의 구간을 찾아 `IM = MulDivCeil(N, ScaleInt128, MaxLeverage)`, `MM = MulDivCeil(IM, 1, 2)`(유지증거금 = 최대레버리지 개시증거금의 50%, 올림 양자화)로 산출합니다.
    - *HIP-3 `MarginIsolated`*: `IM = max(0, N × IMR_tier / 10000 - im_deduction)`, `MM = max(0, N × MMR_tier / 10000 - maintenance_amount)`를 구간선형 산출해 해당 종목의 `IsolatedLocked`에 대해서만 독립 평가합니다(`im_deduction` 미지정 `0`이고 다중 티어인 경우 구간 연속성 `im_deduction_k = im_deduction_{k-1} + max_notional_{k-1} × (imr_k - imr_{k-1}) / 10000`으로 자동 도출).

### 4. 복식부기 원장 (`GL Control` + Phase 2a 실거래 Subledger), 격리 정책 및 마진 엔진

기존 `internal/ledger`의 단일통화 구조체와 미연결 다통화 코드(1,227 LOC)를 폐기하고, 네이티브 자산(`AssetID`)별 복식부기 전표 중심 원장으로 교체합니다. Phase 1은 `internal/ledger`에 물리 계좌(`Realm`)별 `GL Control`(`CoAKey`에 `Realm`·`SleeveID` 포함, 단일 원장 계층)을 구현하고, Phase 2a 실거래 진입 시 KIS 공유 계좌용 다중 슬리브 Subledger(`sleeve_subledger.go`)와 교차 주문 사전 차단기(`sleeve_guard.go`)는 `courtSourceDirs` 밖인 Tier 3 `internal/execution`에 구현합니다([D6](#resolved-design-decisions), [D7](#resolved-design-decisions)).

```text
Physical Venue Account (GL Control in internal/ledger, 1:1 with Realm)
  ├── Assets / Liabilities / Equity / Income / Expense (per native AssetID & InstrumentID)
  ├── MarginEngine (accepts injected spec.MarginRule: P1 MarginCashOnly | CEXCross; P3a internal/hlmargin HyperliquidMargin [Cross|Isolated])
  ├── SettlementLifecycle Pending Buckets (T+2 Unsettled)
  └── Phase 2a Live Subledger Layer (in internal/execution): Σ(Sleeve Subledgers + SYSTEM) == GL Control (0-ULP)
        ├── [Margin/Perp Venues: Binance, Hyperliquid] 1:1 Sub-Account Isolation
        │     ├── SYSTEM Subledger (Unallocated Cash)
        │     └── Single Active Strategy Sleeve (Zero One-Way Netting, Zero Cross-Sleeve Contagion, Pre-funded BNB Fee Pool)
        └── [MarginCashOnly Spot Venue: KIS] Shared Account with Pre-Trade Opposing-Order Block
              ├── SYSTEM Subledger (Unallocated KRW Cash)
              ├── Sleeve A Subledger (e.g. ETF Universe)
              └── Sleeve B Subledger (e.g. Tender/Rights Universe; opposing same-symbol orders blocked pre-trade)
```

#### 4.1 계좌 격리 정책 및 원가 추적 규칙

- **거래소별 계좌 격리 정책 ([D6](#resolved-design-decisions))**:
  - **마진/파생 거래소 (Binance, Hyperliquid)**: 네이티브 서브계좌/볼트로 **1 `Realm` = 1 활성 전략 슬리브(`DefaultSleeveID`, 사전 예치 `BNB` 수수료 풀 귀속) + `SYSTEM` 대기현금** 1:1 격리를 강제해 One-Way 상계 충돌, 슬리브 간 CEX 자전거래 방지(Self-Trade Prevention, STP) 취소, 타 슬리브 연쇄 강제청산을 차단합니다.
  - **`MarginCashOnly` 현물 거래소 (KIS)**: 동일 `Realm` 내 다중 슬리브 공유를 허용하되 동일 `InstrumentID` 반대 포지션·교차 호가 주문을 주문 전 차단합니다.
- **원가 추적 규칙 (현물 FIFO `lots.go` vs 선형 Perp 가중평균 진입가[WAEP]) & 비가법적 잔차 귀속**:
  - 현물·주식·ETF(`MarketType != "perp"`)는 `internal/ledger/lots.go` 로트 풀을 `(Realm, SleeveID, InstrumentID)` 키잉(Specific ID/FIFO)하며 불변식 `∀(Realm, SleeveID, InstrumentID): Σ OpenLots.Qty == PositionInventory && Σ OpenLots.CostBasis == PositionCost`를 상시 유지합니다. 인적분할(`spinoff.go`)과 멀티슬리브 기업행동(`102`–`106`)은 총 원가(`Σ lot.CostBasis`)를 먼저 1회 분할한 뒤 앞 $N-1$개 로트에 `MulDivFloor`, 마지막 로트에 잔여 원가를 귀속(telescopic sum)해 `|RoundingDust| <= 1 ULP`를 보존합니다.
  - 선형 무기한선물(`MarketType == "perp"`)은 WAEP로 원가를 관리하며 부분 청산 시 `PerpLongNotional`/`PerpShortNotional` 해제는 `MulDivFloor(entryNotional, closeQty, openQty)`(전량 청산 시 잔액 전액)로 고정합니다.
  - KIS 공유 계좌의 정수주(`AllowFractionalQty = false`) 비가법적 기업행동(병합·주식배당·인적분할)은 **물리 `GL Control` 총 수량·CIL을 먼저 확정**한 뒤 슬리브별 `floor` 배분하고 잔여 정수주·CIL 잔차를 `SYSTEM`에 귀속합니다. 계좌 단위 배당 원천징수 절사는 슬리브별 세액 `ceil`(순배당 `floor`) 배분 후 양(+)의 순배당 잔차를 `SYSTEM`에 대변 귀속해 `Σ(Sleeve Subledgers + SYSTEM) == GL Control (0-ULP)`을 유지합니다. `SYSTEM` 잔여주는 타 슬리브 자기 보유 로트 매도(`Sell`)를 `sleeve_guard.go`에서 차단하지 않으며 텔레메트리 경보 후 수동/`emergency-flatten`으로 정리합니다.

#### 4.2 계정과목(CoA), `CrossEquity`/`AccountEquity` & Phase 1 동결 `GLControl` API

- **계정과목(CoA) 키 및 정상 잔액**: `(Realm, SleeveID, AssetID, InstrumentID, Bucket)` (`Realm`에 `Env`/`VenueID`/`AccountID` 포함) — `CoAKey`는 `GLSnapshot.Balances`의 JSON 직렬화 및 `snapshot.json` `sha256` 결정성을 위해 `encoding.TextMarshaler`/`TextUnmarshaler`를 구현합니다(정규 문자열 형식 `"<realm>|<sleeve_id>|<asset_id>|<instrument_id_or_empty>|<bucket>"`, `SleeveID`/`AssetID` 내 `|` 금지). 현금·자본·계좌 공통 이자 버킷은 `InstrumentID = zero`, 종목 범위 버킷(`PositionInventory`, `PositionCost`, `ShortInventory`, `ShortLiability`, `PerpLongNotional`, `PerpShortNotional`, `LockedCollateral`, `RealizedPnL`, `FundingPnL`, `DividendIncome`, 및 종목 귀속 비용·부채 `FeeExpense`, `TaxExpense`, `BorrowExpense`, `BorrowPayable`, `LiquidationAdjustment`)은 대상 `InstrumentID`를 지정합니다. `UnrealizedPnL`은 비-전표 동적 MTM 계산 뷰로 분리해 Perp 진입 시점 `UnrealizedPnL == 0`을 보장합니다.
  - 차변 정상(Asset/Expense) 계정은 `SettledCash`, `UnsettledCash`, `LockedCollateral`, `PositionInventory`(롱 수량), `PositionCost`(현물 롱 원가), `PerpLongNotional`(선형 Perp 롱 진입 명목원가), `FeeExpense`, `TaxExpense`, `BorrowExpense`, `LiquidationAdjustment`(양방향: 강제청산 손실 차변, 파산 시 보험기금 보전 대변)로 구성합니다.
  - 대변 정상(Liability/Equity/Income/Clearing) 계정은 `PaidInCapital`(초기자본), `ShortLiability`(현물 공매도 부채), `ShortInventory`(숏 수량), `BorrowPayable`(KRX 공매도 현금 부족 시 미지급 대차수수료·배당상당액 부채), `PerpShortNotional`(선형 Perp 숏 진입 명목원가), `RealizedPnL`, `FundingPnL`, `DividendIncome`, `InterestIncome`, `TradingClearing`(기초자산 수량 청산 계정), `PerpNotionalClearing`(Perp 명목원가 청산 계정), `SleeveTransferClearing`(KIS 멀티슬리브 `SYSTEM` 잔여주 원가 이관 대칭 청산 계정 — 물리 GL 전체 합산 `Σ == 0`), `FXTranslation`, `RoundingDust`(양방향 조정)로 구성합니다.
- **`CrossEquity` vs `AccountEquity` 분리 (FX 환산·방향별 호가 마크·`.RT` 내재가치·담보 헤어컷)** (`GLControl` 내부 백테스트 vs 온라인/포렌식 분기[`LocateID`, `InsuranceCredit`]는 `realm.Env == spec.EnvBacktest` vs `EnvPaper|EnvLive`로 판별하며 `NewRuntimeState`가 `cfg.Mode`와의 일관성을 사전 검증):
  - *`FXLookup` 3단계 & 신선도 상한*: `FXLookup(from, to)`는 (1) `from == to` → `(fixed.ScaleInt128, nowUs, true)`, (2) 직방향 `"<from>/<to>"` 조회, (3) 미존재 시 역방향 `"<to>/<from>"`의 `invRate > 0`이면 `(MulDivFloor(ScaleInt128, ScaleInt128, invRate), invTsUs, true)` 역산(양측 부재·`invRate <= 0` 시 `(0, 0, false)` → `ErrStaleFX`)합니다. `24x7` 캘린더는 온라인에 `MaxMarkStalenessDuration`/`MaxFXStalenessDuration`, `SimulatedBacktest`·`Court` P2에 **`max(설정값, 2 × bar_interval)`**, 세션 캘린더(`KRX`/`NYSE`)는 `MaxMarkStalenessSessions`/`MaxFXStalenessSessions`를 적용합니다.
  - *방향별 호가(`QuoteL1`/`BookL2`) & 마크 갱신*: `MarkIndex`는 `(Price, IndexPrice, UnderlyingRefClose, TsUtcUs)`를 갱신하고 `Bar`/`TradeTick`은 `(Price, TsUtcUs)`를 갱신하며 기존 `IndexPrice`/`UnderlyingRefClose`를 보존(`perp`는 신선한 `MarkIndex` 필수, `Bar.Close` 폴백 금지)합니다. `QuoteL1`/`BookL2`는 `IndexPrice`/`UnderlyingRefClose`를 보존한 채 양측 호가 `> 0`일 때 `(BidPrice, BidTsUtcUs, HasBid=true)`·`(AskPrice, AskTsUtcUs, HasAsk=true)`를 독립 갱신하며, **단측 호가 시 반대측을 보수 경계(`ask-only` → `BidPrice = min(BidPrice, ask)`, `bid-only` → `AskPrice = max(AskPrice, bid)`)하되 누락 방향 `BidTsUtcUs`/`AskTsUtcUs`는 불변**입니다. `spot`/`equity`/`etf` 평가가는 롱 `BidPrice`/`BidTsUtcUs` 우선(부재 시 `Price`/`TsUtcUs`), 숏 `AskPrice`/`AskTsUtcUs` 우선, 무포지션은 양측 존재 시 `(BidPrice+AskPrice)/2`·그 외 `Price`를 씁니다.
  - *무바 `.RT` 내재가치 & `BNB` 환산*: `GLSnapshot.EntitlementSpecs[sleeveID][id]` 보유 `.RT`에 자체 신선 마크가 없으면 기초자산(`UnderlyingInstrumentID`) 롱 매도가능가(`BidPrice` 우선·부재 시 `Price`)로 내재가치 `max(0, UnderlyingSellablePrice - SubscriptionPrice)`를 평가하며 `<= SubscriptionPrice` 시 `0` 마크 허용(`TerminalPositionMark.ZeroBasisEntitlement = true`; 기초자산 마크 노후·누락 시 `ErrStaleMark`). 제3통화 `BNB` 잔고는 `FXRate("BNB/<Quote>")` 우선·부재 시 신선한 `MarkPrice(BINANCE:spot:BNB<Q>) × FXRate(<Q>/<Quote>)`로 환산(노후·누락 시 에러)합니다.
  - **`CrossEquity(nowUs, quoteAsset, marks, fx)`** (교차마진·공매도 지급여력·`FreeMargin` 전용): 자산별 교차 담보 합계 `netCross(asset) = SettledCash(asset) + UnsettledCash(asset) + Σ_{cross_perp(marginAsset==asset)} LockedCollateral`을 먼저 합산한 뒤, 양(+)의 담보(`netCross(asset) > 0`)에만 `(1 - spec.HaircutOrDefault(VenueSpec.MarginCollateralHaircutBps, asset)/10000)`을 곱하고 음(-)의 결손 부채(`netCross(asset) < 0`)는 `1.0`(헤어컷 0%)으로 차감합니다(`MarginIsolated` 제외; `spec.HaircutOrDefault`는 미등록 키[`BNB` 등]에 `10000` 반환, 담보 적격 현금·스테이블코인은 `venues.json`에 명시적 `0` 등록):

    ```text
    CrossEquity =
        Σ_asset (netCross(asset) > 0 ? netCross(asset) × (1 - HaircutOrDefault(asset)/10000) : netCross(asset)) × FX(asset -> quoteAsset)
      + Σ_cross_perp UnrealizedPnL × FX(marginAsset -> quoteAsset)
      + Σ_spot_long  (PositionInventory × MarkPrice × FX(quote -> quoteAsset) × (1 - ListingSpec.CollateralHaircutBps/10000))
      - Σ_spot_short (ShortInventory × MarkPrice × FX(quote -> quoteAsset))
      - Σ_borrow_payable BorrowPayable × FX(asset -> quoteAsset)
    ```

  - **`CrossAccountEquity(nowUs, quoteAsset, marks, fx)`** (교차마진 파산 판정 전용, Phase 1 동결): `AccountEquity`에서 비소구 `MarginIsolated` 포지션과 담보 인정률 `0%`인 제3통화 수수료 풀(`BNB`)을 제외한 헤어컷 미적용 교차마진 계좌 순자산입니다. `MarginCross` 계좌의 모든 교차마진 포지션 청산 완료 후 `CrossAccountEquity < 0`일 때만 각 결손 자산별로 `ApplyInsuranceClearance`를 1회씩 호출합니다.
  - **`AccountEquity(nowUs, quoteAsset, marks, fx)`** (NAV 보고·MTM 킬스위치용, 헤어컷 미적용 시장가치 — `BNB` 수수료 풀 시가 및 비소구 격리 포지션 반영):

    ```text
    AccountEquity =
        Σ_asset (SettledCash + UnsettledCash) × FX(asset -> quoteAsset)
      + Σ_cross_perp (LockedCollateral + UnrealizedPnL) × FX(marginAsset -> quoteAsset)
      + Σ_spot_long  (PositionInventory × MarkPrice × FX(quote -> quoteAsset))
      - Σ_spot_short (ShortInventory × MarkPrice × FX(quote -> quoteAsset))
      - Σ_borrow_payable BorrowPayable × FX(asset -> quoteAsset)
      + Σ_isolated_perp max(0, LockedCollateral_iso + UnrealizedPnL_iso) × FX(marginAsset -> quoteAsset)
    ```

- **현물 매수력, 공매도 매도대금 구속·상환 결제 상계 & 대기 주문 예약 산식**:
  - *대기 `WorkingOrders` 예약 (`ReservedCash`, `ReservedIM` — `MarginQuery` 필드명 정본)*: `ReduceOnly == true`인 주문은 현금·IM 예약액을 항상 `0`으로 처리합니다. 비-`ReduceOnly` 활성 주문의 기준가 `refPx`는 `OrderMarket`이면 `st.lastMarks[id]`(노후·누락 시 거부; 온라인 `EnvPaper`/`EnvLive`의 `OrderMarket`/`TIFMOO` 매수 주문은 `st.lastMarks[id] × (1 + VenueSpec.MarketOrderReserveBufferBps/10000)` 상한가 버퍼 적용 — KRX `3000 bps`, 크립토 `500 bps`)로, `OrderLimit`/`OrderStopLimit`이면 현물 매수는 `LimitPrice`로, 파생·공매도는 롱·숏 모두 보수적 명목 산출을 위해 `max(LimitPrice, st.lastMarks[id])`로 확정합니다. 현물 매수 예약 현금은(이하 수식은 수학적 의사코드이며 구현은 checked `Int128` 메서드와 `ScaleInt128` 사용) `spotBuyNotional = MulDivCeil(refPx, remQty, ScaleInt128)`, `FeeReserve = MulDivCeil(spotBuyNotional, TakerFeeBps + SlippageBps + (NXT ? NXTSlippageExtraBps : 0), 10000)`, `spotBuyGrossReserve = spotBuyNotional + FeeReserve`(현물 `MarginCashOnly` 매수력 검사는 전액 `spotBuyGrossReserve`를 `ReservedCash`로 전달)로, 파생·공매도 예약 IM(`ReservedIM`)은 `MarginRule.InitialMargin(MarginContext{OrderDeltaQty: ±remQty, MarkPrice: refPx, ...})`로 산출해 `FreeMargin` 및 신규 주문 가용 현금에서 차감합니다.
  - *현물 매수력 & 공매도 상계*: `MarginCashOnly` 현물 계좌의 신규 롱 매수 가능 금액은 현물/주식 공매도 매도대금 중 `SettledCash`에 실제 유입·구속된 순구속분(`MarketType != "perp"` 한정 `netShortEncumbrance = max(0, max(ShortLiability, ShortInventory × MarkPrice) - shortSaleUnsettledCash)`, T+0..T+2 `UnsettledCash` 체류 기간 이중 차감 방지)을 차감한 `max(0, SettledCash - netShortEncumbrance - ReservedCash)`로 제한하고 공매도 포지션 보유 중 신규 롱 진입 시 `margin_krx.go`의 `FreeMargin` 검사를 일관 적용해 T+2 결제 후 공매도 대금의 이중 사용·음수 `SettledCash`를 차단합니다. 단, KRX T+0/T+1 공매도 상환(`Cover`)에 한해 동일 `SleeveID`의 공매도 매도대금 `UnsettledCash`와 상계할 수 있습니다.
- **Phase 1 `GLControl` 동결 공개 API (`internal/ledger/{coa.go,journal.go,physical_gl.go}`)**: Phase 2a–3b `internal/execution`이 `internal/ledger`를 수정하지 않도록([D9](#resolved-design-decisions)) 아래 타입과 메서드(전부 `<= 4` 인자 준수)를 Phase 1에 동결합니다. 모든 전표 입력 DTO는 `SleeveID`와 불변 `Correlation`을 포함합니다:

  ```go
  package ledger

  var (
      ErrInsufficientCash         = errors.New("ledger: insufficient settled cash")
      ErrInsufficientMargin       = errors.New("ledger: insufficient margin")
      ErrLocateRequired           = errors.New("ledger: locate_id required for online short entry")
      ErrSpotZeroCrossUnsupported = errors.New("ledger: spot single-fill zero-cross flip unsupported")
      ErrInvalidShortMaturity     = errors.New("ledger: short maturity days out of [1, 365]")
      ErrShortCorpActionConflict  = errors.New("ledger: corporate action conflicts with open short position")
      ErrConservationViolation    = errors.New("ledger: double-entry conservation or rounding dust violation")
      ErrStaleMark                = errors.New("ledger: stale or missing mark price")
      ErrStaleFX                  = errors.New("ledger: stale or missing fx rate")
  )
  type Bucket string           // PascalCase 24종(위 정상 잔액 목록 식별자와 동일)
  type SettlementSource string // "long_sale" | "short_sale"
  const (
      SettlementLongSale  SettlementSource = "long_sale"
      SettlementShortSale SettlementSource = "short_sale"
  )
  type CoAKey struct {
      Realm        spec.Realm
      SleeveID     string
      AssetID      spec.AssetID
      InstrumentID spec.InstrumentID
      Bucket       Bucket
  } // encoding.TextMarshaler / TextUnmarshaler: "<realm>|<sleeve_id>|<asset_id>|<instrument_id_or_empty>|<bucket>"

  type PostingLine struct { Key CoAKey; Debit, Credit fixed.Int128 }
  type JournalEntry struct {
      Seq         uint64
      AvailUs     int64
      Kind        string
      EpisodeID   uint64 // ApplySettlement가 만기 PendingSettlement.EpisodeID를 복사 반환(P3 원 에피소드 유휴이자 귀속용, 그 외 0)
      Correlation spec.CorrelationEnvelope
      Lines       []PostingLine
  }
  type CostLot struct {
      SleeveID        string            `json:"sleeve_id"`
      InstrumentID    spec.InstrumentID `json:"instrument_id"`
      IsShort         bool              `json:"is_short"`
      Qty             fixed.Int128      `json:"qty"`
      CostBasis       fixed.Int128      `json:"cost_basis"`
      UnitCost        fixed.Int128      `json:"unit_cost"`
      OpenedAvailUs   int64             `json:"opened_avail_us"`
      MaturityAvailUs int64             `json:"maturity_avail_us"`
      LocateID        string            `json:"locate_id,omitempty"`
  }
  type PendingSettlement struct {
      ID              uint64            `json:"id"`
      EpisodeID       uint64            `json:"episode_id"`
      SleeveID        string            `json:"sleeve_id"`
      SourceKind      SettlementSource  `json:"source_kind"`
      Asset           spec.AssetID      `json:"asset"`
      InstrumentID    spec.InstrumentID `json:"instrument_id"`
      MaturityAvailUs int64             `json:"maturity_avail_us"`
      RemainingAmount fixed.Int128      `json:"remaining_amount"`
  }
  type BootstrapPosition struct {
      SleeveID       string            `json:"sleeve_id"`
      InstrumentID   spec.InstrumentID `json:"instrument_id"`
      SignedQty      fixed.Int128      `json:"signed_qty"`
      AvgEntry       fixed.Int128      `json:"avg_entry"`
      IsolatedLocked fixed.Int128      `json:"isolated_locked,omitempty"` // MarginIsolated 격리 담보
      InitialMargin  fixed.Int128      `json:"initial_margin,omitempty"`  // MarginCross Perp 초기 IM(walletBalance 분할용)
      MarginMode     spec.MarginMode   `json:"margin_mode"`
  }
  type BootstrapRequest struct {
      AvailUs           int64                                    `json:"avail_us"`
      DefaultSleeveID   string                                   `json:"default_sleeve_id,omitempty"` // 단일 슬리브 부트스트랩 시 잔고 배분 대상; KIS 멀티슬리브 시 "" (SYSTEM 잔류 후 SleeveAllocations 분배)
      SettledBalances   map[spec.AssetID]fixed.Int128            `json:"settled_balances"`            // 거래소 walletBalance / 확정 현금
      UnsettledBalances map[spec.AssetID]fixed.Int128            `json:"unsettled_balances,omitempty"`
      SleeveAllocations map[string]map[spec.AssetID]fixed.Int128 `json:"sleeve_allocations,omitempty"` // KIS 멀티슬리브 SYSTEM -> Sleeve 배분
      Positions         []BootstrapPosition                      `json:"positions,omitempty"`
      Correlation       spec.CorrelationEnvelope                 `json:"correlation"`
  }
  type EntitlementSpec struct {
      UnderlyingInstrumentID spec.InstrumentID `json:"underlying_instrument_id"`
      SubscriptionPrice      fixed.Int128      `json:"subscription_price"`
      GrantAvailUs           int64             `json:"grant_avail_us"`
  }
  type GLSnapshot struct {
      Balances              map[CoAKey]fixed.Int128               `json:"balances"`
      OpenLots              []CostLot                             `json:"open_lots"`
      ShortLots             []CostLot                             `json:"short_lots"`
      PendingSettlements    []PendingSettlement                   `json:"pending_settlements"`
      LockedQty             map[CoAKey]fixed.Int128               `json:"locked_qty"`
      EntitlementSpecs      map[string]map[spec.InstrumentID]EntitlementSpec `json:"entitlement_specs"` // sleeve_id -> instrument_id -> EntitlementSpec (KIS 멀티슬리브 간 .RT 스펙 충돌 차단)
      LastInterestAccrualUs map[spec.AssetID]int64                `json:"last_interest_accrual_us"`
      LastBorrowAccrualUs   map[spec.InstrumentID]int64           `json:"last_borrow_accrual_us"`
      NextSeq               uint64                                `json:"next_seq"`
  }
  type MarkQuote struct {
      Price              fixed.Int128 `json:"price"`
      TsUtcUs            int64        `json:"ts_utc_us"`
      BidPrice           fixed.Int128 `json:"bid_price,omitempty"`
      BidTsUtcUs         int64        `json:"bid_ts_utc_us,omitempty"`
      AskPrice           fixed.Int128 `json:"ask_price,omitempty"`
      AskTsUtcUs         int64        `json:"ask_ts_utc_us,omitempty"`
      IndexPrice         fixed.Int128 `json:"index_price,omitempty"`
      UnderlyingRefClose fixed.Int128 `json:"underlying_ref_close,omitempty"`
      HasBid             bool         `json:"has_bid,omitempty"`
      HasAsk             bool         `json:"has_ask,omitempty"`
  }
  type MarkLookup func(spec.InstrumentID) (MarkQuote, bool)
  type FXLookup func(from, to spec.AssetID) (fixed.Int128, int64, bool)
  type MarginQuery struct {
      NowUs        int64 // 시점 기준 마크·FX 신선도 검증용(no_clock_wall 준수)
      Asset        spec.AssetID
      ReservedCash fixed.Int128 // FreeMargin 호출 시 헤어컷 반영 OpenOrderSpotHaircutReserve 전달(MarginCashOnly 매수력 검사는 전액 ReservedCash 사용)
      ReservedIM   fixed.Int128
      Marks        MarkLookup
      FX           FXLookup
  }

  type FillPosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID; Side spec.Side
      Qty, Price, MarkPrice, Fee, Tax fixed.Int128; FeeAsset spec.AssetID
      EpisodeID              uint64        // 백테스트 P3 활성 에피소드 ID(T+N PendingSettlement 귀속용, 기본 0)
      LocateID               string        // 온라인 AllowShort 공매도 신규 진입 시 필수(미지정 시 ErrLocateRequired; 백테스트 선택)
      PostFillIsolatedLocked *fixed.Int128 // 선택: MarginIsolated 체결 후 목표 절대 LockedCollateral(clearinghouseState 스냅샷 대사 시 사용; 백테스트·WS 실시간 체결은 nil이며 온라인 WS 차액은 후속 isolated_collateral_adjusted LEDGER_EVENT로 동기화)
      Correlation            spec.CorrelationEnvelope
  }
  type FundingPosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID
      Rate, MarkPrice fixed.Int128; SettledOverride *fixed.Int128; Correlation spec.CorrelationEnvelope
  }
  type CorpActionPosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID; Kind timeline.CorpActionKind
      EntitlementInstrumentID spec.InstrumentID // 자회사(Spinoff)·신주인수권(RightsEntitlement/Exercise) 대상 종목 ID
      CashPerShare fixed.Int128; Num, Den int64; TaxBps fixed.Bps
      AllocationOverride *timeline.CorpActionAllocationOverride; Correlation spec.CorrelationEnvelope
  }
  type SettlementRequest struct {
      AvailUs         int64
      SleeveID        string
      Asset           spec.AssetID   // 온라인 SettledOverride 지정 시 대상 통화
      SettledOverride *fixed.Int128  // 온라인 브로커 미결제 정산 오버라이드(부트스트랩 UnsettledCash 포함 직접 정산 + 기존 매칭 PendingSettlement FIFO 차감; nil 시 백테스트 만기 PendingSettlement 순회)
      Correlation     spec.CorrelationEnvelope
  }
  type InterestPosting struct {
      AvailUs int64; SleeveID string; Asset spec.AssetID; Marks MarkLookup; FX FXLookup // MarginCross 타 통화 음수 SettledCash 환산 차감용(SettledOverride != nil 시 생략 가능)
      SettledOverride *fixed.Int128; Correlation spec.CorrelationEnvelope
  }
  type BorrowFeePosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID; Marks MarkLookup
      SettledOverride *fixed.Int128; Correlation spec.CorrelationEnvelope
  }
  type FXPosting struct {
      AvailUs int64; SleeveID string; FromAsset, ToAsset spec.AssetID
      FromAmount, Rate, Fee fixed.Int128; FeeAsset spec.AssetID; Correlation spec.CorrelationEnvelope
  }
  type LiquidationPosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID
      CloseQty, ExecPrice, MarkPrice, Fee, InsuranceCredit fixed.Int128
      FeeAsset               spec.AssetID  // 비지정("") 시 QuoteAsset/MarginAsset 기본; Binance BNB 등 제3통화 수수료 지원
      PostFillIsolatedLocked *fixed.Int128 // 선택: MarginIsolated 부분 강제청산/ADL 후 목표 절대 LockedCollateral(nil 시 백테스트 규칙 계산)
      Correlation            spec.CorrelationEnvelope
  }
  type InsuranceClearancePosting struct {
      AvailUs int64; SleeveID string; Asset spec.AssetID
      Amount fixed.Int128; Correlation spec.CorrelationEnvelope // 교차마진 전 포지션 청산 후 CrossAccountEquity < 0 시 각 결손 자산별 1회 보전
  }
  type IsolatedCollateralPosting struct {
      AvailUs int64; SleeveID string; InstrumentID spec.InstrumentID
      Delta fixed.Int128; Correlation spec.CorrelationEnvelope
  }
  type CashFlowPosting struct {
      AvailUs int64; SleeveID string; Asset spec.AssetID
      Delta fixed.Int128; ReasonCode string; Correlation spec.CorrelationEnvelope
  }

  func NewGLControl(realm spec.Realm, reg *spec.Registry, interner spec.InstrumentInterner, marginRule spec.MarginRule) (*GLControl, error) // interner.BoardFor로 동적 KRX 템플릿 해석(<= 4 인자 준수)
  func (g *GLControl) SetMinStalenessDuration(d time.Duration) // 24x7 백테스트/Court용 최소 마크·FX 신선도 하한(2 × bar_interval; 온라인은 0)
  func (g *GLControl) Snapshot() (GLSnapshot, error)
  func (g *GLControl) Restore(snap GLSnapshot) error
  func (g *GLControl) ApplyBootstrap(req BootstrapRequest) ([]JournalEntry, error)
  func (g *GLControl) ApplyFill(req FillPosting) ([]JournalEntry, error) // 일반 1건, 선형 Perp 단일 체결 플립 2건
  func (g *GLControl) ApplyFunding(req FundingPosting) (JournalEntry, error)
  func (g *GLControl) ApplyCorpAction(req CorpActionPosting) ([]JournalEntry, error)
  func (g *GLControl) ApplySettlement(req SettlementRequest) ([]JournalEntry, error)
  func (g *GLControl) ApplyInterest(req InterestPosting) ([]JournalEntry, error)
  func (g *GLControl) ApplyBorrowFee(req BorrowFeePosting) ([]JournalEntry, error)
  func (g *GLControl) ApplyLiquidation(req LiquidationPosting) (JournalEntry, error)
  func (g *GLControl) ApplyInsuranceClearance(req InsuranceClearancePosting) (JournalEntry, error)
  func (g *GLControl) ApplyIsolatedCollateral(req IsolatedCollateralPosting) (JournalEntry, error)
  func (g *GLControl) ApplyExternalCashFlow(req CashFlowPosting) (JournalEntry, error)
  func (g *GLControl) ApplyFX(req FXPosting) (JournalEntry, error)
  func (g *GLControl) Balance(key CoAKey) fixed.Int128
  func (g *GLControl) OpenLots(sleeveID string, id spec.InstrumentID) []CostLot  // 롱 로트 전용
  func (g *GLControl) ShortLots(sleeveID string, id spec.InstrumentID) []CostLot // 공매도 로트 전용
  func (g *GLControl) CrossEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error)
  func (g *GLControl) CrossAccountEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error)
  func (g *GLControl) AccountEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error)
  func (g *GLControl) FreeMargin(req MarginQuery) (fixed.Int128, error)
  ```

#### 4.3 복식부기 분개 템플릿, 마진 규칙 및 강제청산

- **거래 유형별 복식부기 분개 템플릿 (매 전표 자산 `AssetID`별 `ΣDebit == ΣCredit` O(1) 보존)**:
  - **초기자본 입금 & 브로커 부트스트랩(`ApplyBootstrap`)**:
    - 초기자본 입금: `Dr SettledCash(Asset) / Cr PaidInCapital(Asset) = InitialAmount`.
    - 브로커 개시잔고 적재(`ApplyBootstrap`):
      1. *확정 현금 & `MarginCross` Perp 분할 (이중 계상 방지)*: 현금 적재 대상 슬리브 `cashSleeve`는 `len(SleeveAllocations) == 0 && DefaultSleeveID != ""`인 단일 슬리브 모드에서 `DefaultSleeveID`, KIS 멀티슬리브 모드에서 `"SYSTEM"`으로 결정합니다. `MarginCross` Perp 포지션이 존재하는 자산은 거래소 `walletBalance`를 `settledPart = walletBalance - Σ_cross InitialMargin`과 `lockedPart = Σ_cross InitialMargin`으로 분할해 `SettledCash + Σ_cross LockedCollateral == walletBalance` 0-ULP 일치를 보장합니다(`settledPart >= 0`이면 `Dr SettledCash(cashSleeve) / Cr PaidInCapital(cashSleeve) = settledPart`, 미실현 이익 충당 등으로 `settledPart < 0`이면 `Dr PaidInCapital(cashSleeve) / Cr SettledCash(cashSleeve) = -settledPart`; 각 `MarginCross` 포지션에 `Dr LockedCollateral(Sleeve, MarginAsset, ID) / Cr PaidInCapital(Sleeve, MarginAsset) = pos.InitialMargin`).
      2. *미결제 대금*: `Dr UnsettledCash(cashSleeve, Asset) / Cr PaidInCapital(cashSleeve, Asset)`로 전기합니다.
      3. *KIS 멀티슬리브 자본 배분(`len(SleeveAllocations) > 0`)*: `Dr SettledCash(SleeveID, Asset) / Cr SettledCash(SYSTEM, Asset)`로 전기하며 잉여 현금은 `SYSTEM`에 잔류합니다.
      4. *기존 보유 포지션*: 현물 롱 `Dr PositionCost(Quote) / Cr PaidInCapital(Quote) = Qty × AvgEntry` + `Dr PositionInventory(Base) / Cr TradingClearing(Base) = Qty`; 공매도 `Dr PaidInCapital(Quote) / Cr ShortLiability(Quote) = |Qty| × AvgEntry` + `Dr TradingClearing(Base) / Cr ShortInventory(Base) = |Qty|`; 선형 Perp는 `MarginIsolated` 시 `Dr LockedCollateral(Sleeve, MarginAsset, ID) / Cr PaidInCapital(Sleeve, MarginAsset) = pos.IsolatedLocked` + 모든 Perp에 `PerpLongNotional`/`PerpShortNotional` ↔ `PerpNotionalClearing` + `PositionInventory`/`ShortInventory` ↔ `TradingClearing`을 전기합니다.
  - **현물 매수**: 결제통화(`AssetID = Quote`) 레그 `Dr PositionCost(Quote, InstrumentID) / Cr SettledCash(Quote) = Notional` + 기초자산(`AssetID = Base`) 레그 `Dr PositionInventory(Base, InstrumentID) / Cr TradingClearing(Base) = Qty`.
    - *수수료 정산 통화 분기*: `FeeAsset == Base`(Binance Spot에서 `BNB` 할인 미적용/소진 시)이면 `Dr FeeExpense(Base, InstrumentID) / Cr PositionInventory(Base, InstrumentID) = Fee`로 분개하고 신규 로트는 순수령 수량(`Qty - Fee`, 원가=`Notional` 유지)으로 기록해 음수 `SettledCash(Base)`와 매도 시 잔고 부족을 차단합니다. `FeeAsset == Quote` 또는 제3통화(`BNB`)이면 `Dr FeeExpense(FeeAsset, InstrumentID) / Cr SettledCash(FeeAsset)`로 분개합니다. `v2` 크립토 현물에서 제3통화 `BNB` 수수료 풀은 1:1 격리 `Realm`의 활성 슬리브 `DefaultSleeveID`(`cashSleeve`) 사전 예치 `SettledCash(BNB)` 전용으로 제한하며(`ApplyBootstrap`·`ApplyFill` 동일 슬리브 귀속), 동일 `Realm`에서 `BNB`를 `BaseCurrency`로 매매하면서 동시에 수수료 풀로 혼용하거나 동일 `BaseCurrency`를 다중 `QuoteAsset` 페어(`BTCUSDT`+`BTCUSDC`)로 교차 매매하는 구성은 `runtime.NewRuntimeState` 및 `internal/execution` 기동(`RunLiveSingleRealm`/`RunLiveMultiSleeve`/`RunLiveHedgeGroup`) 시점의 `Realm`별 활성 유니버스·초기자본 검증에서 fail-closed 거부합니다(정적 카탈로그 `spec.Registry` 로드 시점이 아님; 교차 페어 대체 자산 재분류는 `v3`).
  - **현물 매도(T+N, 보유 롱 청산)**:
    - *결제일 산출*: `N > 0`이면 `PendingSettlement.MaturityAvailUs = cal.DayStartMicros(cal.AddTradingDays(cal.TradingDateAt(fillAvailUs), N))`로 결제일 개시 시각에 정산해 T+2 당일 매수력을 유지합니다.
    - *`T+N` & `FeeAsset == Quote` (KRX 포함)*: `unsettledNet = max(0, Proceeds - Fee - Tax)`와 `cashOverflow = max(0, Fee + Tax - Proceeds)`로 분리해 `Dr UnsettledCash(Quote) = unsettledNet`, `Dr FeeExpense(Quote, InstrumentID) = Fee`, `Dr TaxExpense(Quote, InstrumentID) = Tax`, `Cr SettledCash(Quote) = cashOverflow`(해당 시), `Cr PositionCost(Quote, InstrumentID) = CostBasis`, `Cr/Dr RealizedPnL(Quote, InstrumentID) = Proceeds - CostBasis`로 분개합니다.
    - *`T+0` 또는 제3통화 수수료(`FeeAsset != Quote`)*: 수수료를 `Dr FeeExpense(FeeAsset, InstrumentID) / Cr SettledCash(FeeAsset)`로 별도 분개합니다. 기초자산 레그는 공통으로 `Dr TradingClearing(Base) / Cr PositionInventory(Base, InstrumentID) = Qty`이며 결제일 도래 시 `Dr SettledCash(Quote) / Cr UnsettledCash(Quote)`로 정산합니다.
  - **현물/KRX 단일 체결 0-교차 플립 금지**: 현물·주식·ETF(`MarketType != "perp"`)에서는 `Qty > ShortInventory` 매수 또는 `Qty > PositionInventory` 매도처럼 단일 체결로 0을 교차하는 플립을 허용하지 않고 `ErrSpotZeroCrossUnsupported`로 거부하며, 현물 거래소 실체결 규약에 따라 청산 주문과 반대 신규 주문을 분리 실행합니다(선형 Perp만 단일 체결 2-레그 플립을 지원합니다).
  - **현금배당(롱 수취·공매도 배당상당액 지급) & 유휴현금 이자**:
    - 롱 보유 시 `Dr SettledCash(Quote) / Cr DividendIncome(Quote, InstrumentID)` 및 원천징수(`taxBps = req.TaxBps > 0 ? req.TaxBps : ListingSpec.DividendWithholdingTaxBps`, 기본 `0`, 설정 시 예 `1540 bps`) `Dr TaxExpense(Quote, InstrumentID) / Cr SettledCash(Quote)`로 분개합니다.
    - 공매도 보유(`ShortInventory > 0`) 시 배당락일 배당상당액(Payment-in-Lieu, PIL, 원천징수 0)은 `Dr BorrowExpense(Quote, InstrumentID) / Cr SettledCash(Quote) = ShortInventory × CashPerShare`로 지급하며, `SettledCash` 부족분은 `BorrowPayable(Quote, InstrumentID)`에 적립해 다음 현금 유입·상환 시 동일 `(Realm, SleeveID, AssetID)` 내 정규 `InstrumentID` UTF-8 오름차순으로 결정론적 자동 상계합니다.
    - 유휴현금 이자(`internal/ledger/interest.go`)는 현물 공매도(`MarketType != "perp"`, `ShortLiability > 0`) 순구속분(`netShortEncumbrance = max(0, max(ShortLiability, ShortInventory × MarkPrice) - shortSaleUnsettledCash)`)과 다통화 `MarginCross` 타 통화 교차 순결손 총액(`Σ_{b: netCross(b) < 0} |netCross(b)|`, `netCross(b) = SettledCash(b) + UnsettledCash(b) + Σ_{cross_perp} LockedCollateral(b)`)을 UTF-8 `AssetID` 오름차순으로 양(+) 현금 통화에서 **순차 흡수**(`absorbed_a = min(SettledCash(a), remainingDeficitInA)`, `FXLookup` 환산)하는 `crossDeficitEncumbrance`를 차감해 `freeCash = max(0, SettledCash - netShortEncumbrance - crossDeficitEncumbrance)`를 산출합니다(P3 `NetCashFlowRFInt` `ΔfreeCash` 동일). `ApplyBootstrap`은 `req.AvailUs > 0`일 때만 `LastInterestAccrualUs[asset] = req.AvailUs`를 설정하며, `ApplyInterest`(`SettledOverride == nil`)는 `lastAccrualUs == 0` 최초 호출 시 `LastInterestAccrualUs[asset] = req.AvailUs` 시드 후 빈 `[]JournalEntry`(`0` 이자)를 반환합니다. `days = cal.TradingDateAt(availUs).DaysSince(cal.TradingDateAt(lastAccrualUs))`에 공용 **`AccrueDailyCompoundFloor(principal fixed.Int128, rateBps fixed.Bps, days int64) (fixed.Int128, error)`**(`acc := principal; for d := int64(0); d < days; d++ { acc += MulDivFloor(acc, rateBps, 10000*365) }; return acc - principal`)를 적용해 `Dr SettledCash(Asset) / Cr InterestIncome(Asset)` 분개합니다(`RFBenchmark`·`NetCashFlowRFInt` 공용). `ApplyInterest`/`ApplyBorrowFee`의 `SettledOverride != nil` 경로는 `Marks` 검증 및 `days <= 0`/`availUs <= LastAccrualUs` 게이트를 우회해 직접 전기하고 워터마크만 `max(prev, availUs)` 갱신합니다.
  - **기업행동(`ApplyCorpAction`) 12종(`sub_kind 101..112`) 복식부기 분개 표**(`Num/Den`은 항상 **사후 총주식 배수** 예: 2:1 분할=`2/1`, 1:3 역분할=`1/3`, 10% 무상증자/주식배당=`11/10`, 2:1 감자=`1/2`; 전 항목 `AssetID`별 `ΣDebit == ΣCredit` 및 `|RoundingDust| <= 1 ULP` O(1) 보존):
    - `101 CashDividend`: 위 현금배당 분개를 적용합니다. KIS 멀티슬리브 `SYSTEM` 잔차(`oldQty == 0 && AllocationOverride.GrossCashOverride > 0`)는 `Dr SettledCash(Quote) / Cr DividendIncome(Quote, InstrumentID) = GrossCashOverride`로 분개합니다.
    - `102 StockDividend` / `103 Split` / `104 ReverseSplit`: 신주식 수량 `newQty = floor(oldQty × Num / Den)`(오버라이드 시 `AllocationOverride.NewShares`)과 단주 현금정산 `cilCash`에 대해 수량 레그 `Dr/Cr PositionInventory(Base) ↔ TradingClearing(Base) = |newQty - oldQty|`로 분개하며, 해당 기초자산을 참조하는 보유 `GLSnapshot.EntitlementSpecs[req.SleeveID]` 항목의 행사가 `SubscriptionPrice`를 `MulDivFloor(subPrice, Den, Num)`으로 역스케일링합니다.
      - *단일 계좌 (`AllocationOverride == nil`, `oldQty > 0`)*: `PositionCost`를 유지하고 단주 발생 시 중간 나눗셈 없는 정확 분수식 `cilCost = MulDivFloor(PositionCost, oldQty*Num - newQty*Den, oldQty*Num)`을 `Dr SettledCash(Quote) = cilCash`, `Cr PositionCost(Quote) = cilCost`, `Cr/Dr RealizedPnL(Quote) = cilCash - cilCost`로 분개합니다(공매도 분할/병합은 `ShortInventory` ↔ `TradingClearing` 정수배만 허용).
      - *KIS 멀티슬리브 배분 (`AllocationOverride != nil`, 단일 `SleeveTransferClearing` + `CILCostBasis` 경로 통일)*:
        - **기호 & 연속 배분**: 물리 `GL Control` 총 신주 `GL_new = floor(GL_old × Num / Den)`, `SYSTEM` 잔여주 `glSysRes = GL_new - Σ newQty_s`, 물리 단주 분자 `glCILFrac = GL_old × Num - GL_new × Den`을 먼저 확정합니다(이전 기업행동으로 `oldQty_SYSTEM > 0`인 연속 이벤트는 `SYSTEM`도 1차 보유 슬리브 집합 `s`에 포함해 동일 배분한 뒤 전체 잔여주 `glSysRes` 및 물리 CIL 잔차[`Cr RealizedPnL`]를 `SYSTEM`에 합산).
        - **원가·현금 분할 & 통일 분개**: 각 보유 슬리브 `s`(`oldQty_SYSTEM > 0` 시 `SYSTEM` 포함)의 단주 분자 `rem_s = oldQty_s*Num - newQty_s*Den`, 단주 절사 원가 `fracCost_s = MulDivFloor(oldCost_s, rem_s, oldQty_s*Num)`을 `denom = glSysRes*Den + glCILFrac` 기준으로 물리 CIL 현금 `cilCash_s = (denom == 0 ? 0 : MulDivFloor(glCILCash, rem_s, denom))`, 물리 CIL 원가 `cilCost_s = (denom == 0 ? 0 : MulDivFloor(fracCost_s, glCILFrac, denom))`, `SYSTEM` 이관 원가 `transferCost_s = fracCost_s - cilCost_s`로 상호 배타 분할합니다. 비-`SYSTEM` 기여 슬리브 `s`는 `AllocationOverride.CILCash = cilCash_s`, `CILCostBasis = cilCost_s`, `CostBasisDelta = -transferCost_s`를, `SYSTEM`은 `CILCash = cilCash_SYSTEM + (glCILCash - Σ_s cilCash_s)`(`oldQty_SYSTEM == 0` 시 `glCILCash - Σ_s cilCash_s`), `CILCostBasis = cilCost_SYSTEM`(`oldQty_SYSTEM == 0` 시 `0`), `CostBasisDelta = Σ_{s != SYSTEM} transferCost_s`(자체 보유 `transferCost_SYSTEM`은 `SYSTEM` `PositionCost`에 잔류)를 설정합니다. 물리 `GL Control`과 슬리브별 독립 `GLControl`의 `split.go`는 전 슬리브(`SYSTEM` 포함) 동일하게 `Dr SettledCash = CILCash`, `Cr PositionCost = CILCostBasis`, `Cr/Dr RealizedPnL = CILCash - CILCostBasis`, 및 `CostBasisDelta < 0` 시 `Dr SleeveTransferClearing / Cr PositionCost = -CostBasisDelta`, `CostBasisDelta > 0` 시 `Dr PositionCost / Cr SleeveTransferClearing = CostBasisDelta`를 전기합니다(`Σ SleeveTransferClearing == 0`, `Σ finalCost == Σ oldCost - Σ cilCost`).
    - `105 Spinoff` (`corp_validate.go`에서 `0 < Num && Num < Den` 강제):
      - *단일 계좌(`spinoff.go` KRX 인적분할)*: `AllocationOverride == nil || AllocationOverride.ParentNewShares == nil`일 때 자회사 배정 수량 `childQty = floor(oldQty × Num / Den)`만큼 모회사 수량을 차감(`Dr TradingClearing(Base_parent) / Cr PositionInventory(Base_parent) = childQty`, `parentQty = oldQty - childQty`)하고 자회사 수량을 생성(`Dr PositionInventory(Base_sub, EntitlementID) / Cr TradingClearing(Base_sub) = childQty`)하며, 원가는 `spinCost = MulDivFloor(parentCost, childQty, oldQty)`(§4.1 telescopic sum)로 `Dr PositionCost(Quote, EntitlementID) / Cr PositionCost(Quote, ParentID) = spinCost`를 전기합니다(단주 CIL은 분할 비율 합이 `1` 미만일 때만 적용).
      - *KIS 멀티슬리브 배분 (`G4` 유령 주식 차단 — Phase 1 동결 이중 오버라이드 분개)*: 물리 GL 자회사 배정 수량 `GL_child == 0`(전량 모회사 잔존)이면 `105 Spinoff`를 전 슬리브 no-op으로 단락 처리해 모회사 보유분 몰수를 차단합니다. `GL_child > 0`이면 이전 기업행동으로 `oldQty_SYSTEM > 0`인 경우 `SYSTEM`을 포함한 전 보유 슬리브 `s`에 `parentQty_s = floor(oldQty_s × (Den - Num) / Den)`과 `childQty_s = floor(oldQty_s × Num / Den)`를 1차 배분하고, 모회사 잔여주 `glParentRes = GL_parent - Σ parentQty_s`와 자회사 잔여주 `glChildRes = GL_child - Σ childQty_s`를 모두 `SYSTEM`에 합산해 **전 슬리브 공통 최종 보유 수량**(`SYSTEM`은 `ParentNewShares = parentQty_SYSTEM + glParentRes`, `NewShares = childQty_SYSTEM + glChildRes`)으로 통일합니다. 비-`SYSTEM` 슬리브 `s`의 이관 수량 `transferredQty_s = oldQty_s - parentQty_s - childQty_s`에 대해:
        - `transferredQty_s == 0`이면 `ParentCostBasisDelta = 0`, `CostBasisDelta = 0`으로 설정합니다.
        - `transferredQty_s > 0`이면(`glParentRes + glChildRes >= transferredQty_s > 0` 보장) `transferredCost_s = (parentQty_s + childQty_s == 0 ? oldCost_s : MulDivFloor(oldCost_s, transferredQty_s, oldQty_s))`를 `parentTransfer_s = MulDivFloor(transferredCost_s, glParentRes, glParentRes + glChildRes)`(`ParentCostBasisDelta = -parentTransfer_s`)와 `childTransfer_s = transferredCost_s - parentTransfer_s`(`CostBasisDelta = -childTransfer_s`)로 분할합니다.
        - `SYSTEM`은 `ParentCostBasisDelta = Σ_{s != SYSTEM} parentTransfer_s >= 0`, `CostBasisDelta = Σ_{s != SYSTEM} childTransfer_s >= 0`을 설정합니다.
        - **`spinoff.go` 결정론적 분개 식 (물리 GL·슬리브 GL 공통)**: 모회사 수량을 `oldQty -> *ParentNewShares`, 자회사 수량을 `NewShares`로 조정하고, 원가는 (a) **기여 슬리브**(`ParentCostBasisDelta <= 0 && CostBasisDelta <= 0`): `retainedCost = oldCost + ParentCostBasisDelta + CostBasisDelta`, `finalChildCost = (*ParentNewShares + NewShares == 0 ? 0 : MulDivFloor(retainedCost, NewShares, *ParentNewShares + NewShares))`, `finalParentCost = retainedCost - finalChildCost`, `Dr SleeveTransferClearing = -(ParentCostBasisDelta + CostBasisDelta)`; (b) **수취 슬리브(`SYSTEM`)**(`ParentCostBasisDelta >= 0 && CostBasisDelta >= 0`): `ownChild = (oldCost == 0 || *ParentNewShares + NewShares == 0 ? 0 : MulDivFloor(oldCost, NewShares, *ParentNewShares + NewShares))`, `ownParent = oldCost - ownChild`, `finalParentCost = ownParent + ParentCostBasisDelta`, `finalChildCost = ownChild + CostBasisDelta`, `Cr SleeveTransferClearing = ParentCostBasisDelta + CostBasisDelta`로 전기합니다(부호 혼재는 `ErrConservationViolation` 거부; `Σ SleeveTransferClearing == 0`, `Σ (finalParentCost + finalChildCost) == Σ oldCost`).
    - `106 CapitalReduction` (`corp_validate.go`에서 `0 <= Num && Num < Den && Den > 0` 강제 — `Num == 0` 전량 감자 허용): 감자 수량 감소 레그 `Dr TradingClearing(Base) / Cr PositionInventory(Base) = oldQty - newQty`를 전기합니다. 유상감자 환급(`CashPerShare > 0`)은 `Dr SettledCash(Quote) = refund`, `Cr PositionCost(Quote) = min(PositionCost, refund)`, 초과 시 `Cr RealizedPnL(Quote)`로 분개하며, **전량 감자(`newQty == 0`) 시 잔여 `PositionCost > 0`이 남으면(KIS 멀티슬리브에서는 `CostBasisDelta` 이관 적용 직후) `Dr RealizedPnL(Quote) / Cr PositionCost(Quote)`로 전액 상각**해 0주 포지션 고아 원가를 차단합니다(부분 무상감자는 `PositionCost` 불변). KIS 멀티슬리브(`AllocationOverride != nil`)는 물리 GL `GL_new = floor(GL_old × Num / Den)`·`glSysRes = GL_new - Σ newQty_s`·총 환급 `totalRefund = (GL_old - GL_new) × CashPerShare`를 먼저 확정합니다. 보유 슬리브 `s`(`oldQty_SYSTEM > 0` 시 `SYSTEM` 포함)별로 `refund_s = MulDivFloor(totalRefund, oldQty_s, GL_old)`(잔차 `totalRefund - Σ refund_s`는 `SYSTEM` `GrossCashOverride` 합산)와 환급 후 잔여 원가 `remCost_s = max(0, oldCost_s - refund_s)`를 산출하고, `Num > 0`이면 `rem_s = oldQty_s*Num - newQty_s*Den`, `transferCost_s = (glSysRes == 0 ? 0 : MulDivFloor(remCost_s, rem_s, oldQty_s*Num))`로 비-`SYSTEM` `CostBasisDelta = -transferCost_s`·`SYSTEM` `CostBasisDelta = +Σ_{s != SYSTEM} transferCost_s`를 `SleeveTransferClearing`으로 대칭 이관합니다(`Σ SleeveTransferClearing == 0`).
    - *`102`–`106` KIS 멀티슬리브 `OpenLots` 로트 풀 변이 불변식 (`split.go`·`spinoff.go`·`corp_actions.go`)*: 모든 보유 기여 슬리브(`oldQty_s > 0`, `oldQty_SYSTEM > 0` 포함)는 기존 `OpenLots` 각 로트의 `Qty`·`CostBasis`를 목표 `newQty_s`·`finalCost_s`에 맞춰 telescopic `MulDivFloor`(앞 $N-1$개 `MulDivFloor`, 마지막 로트 잔여 귀속; `newQty_s == 0` 시 전 로트 소거; 축소 결과 `Qty == 0`이 된 로트는 제거하되 잔여 `CostBasis`를 마지막 생존 로트에 합산)로 재조정합니다. `"SYSTEM"` 등 수취 슬리브가 `deltaQty > 0` 및 이관 원가 `> 0`을 수취(예: `glSysRes` 또는 `105 Spinoff` `glParentRes`/`glChildRes`)하면 기존 보유 로트 스케일링 후 신규 합성 `CostLot{Qty: deltaQty, CostBasis: transferredCost, OpenedAvailUs: req.AvailUs}`를 추가해 `Σ OpenLots.Qty == PositionInventory && Σ OpenLots.CostBasis == PositionCost`를 유지합니다.
    - `107 RightsEntitlement`: 신주인수권 증서 수량 부여 `Dr PositionInventory(Base_right, EntitlementID) / Cr TradingClearing(Base_right) = grantedQty`(초기 원가 `0`; KIS 멀티슬리브 `AllocationOverride != nil` 시 `grantedQty = AllocationOverride.NewShares`, `SYSTEM` 잔여주용 `oldQty == 0 && grantedQty > 0` 허용)를 전기하고 `grantedQty > 0`이면 `GLSnapshot.EntitlementSpecs[req.SleeveID][EntitlementID] = EntitlementSpec{UnderlyingInstrumentID: req.InstrumentID, SubscriptionPrice: req.CashPerShare, GrantAvailUs: req.AvailUs}`를 영속 등록합니다.
    - `108 RightsExercise`: 보유 인수권 `entQty`를 소각(`Dr TradingClearing(Base_right) / Cr PositionInventory(Base_right, EntitlementID) = entQty`; KIS 멀티슬리브 `AllocationOverride != nil` 시 행사 수량 `exQty = AllocationOverride.NewShares`, `SYSTEM` 잔여 인수권은 `SYSTEM`에서 동일 경로 행사·소멸)하고 해당 `req.SleeveID`의 잔여 인수권 수량이 `0`에 도달하면 `GLSnapshot.EntitlementSpecs[req.SleeveID]`에서 `EntitlementID` 항목을 제거합니다(내부 맵이 비면 슬리브 키도 정리). 기존 장내 매수 등으로 소각 대상 `entQty`의 FIFO 소비 원가 `entCost > 0`이 존재하는 경우 행사 수량 `exQty > 0`이면 원가를 신주로 이관(`Dr PositionCost(Quote, ParentID) / Cr PositionCost(Quote, EntitlementID) = entCost`), 미행사(`exQty == 0`)이면 만기 소멸 손실(`Dr RealizedPnL(Quote, EntitlementID) / Cr PositionCost(Quote, EntitlementID) = entCost`)로 상각해 고아 원가 잔고를 차단합니다. `exQty > 0`일 때 현금 납입 및 신주 취득 `Dr PositionCost(Quote, ParentID) / Cr SettledCash(Quote) = exQty × CashPerShare` + `Dr PositionInventory(Base, ParentID) / Cr TradingClearing(Base) = exQty`를 함께 전기합니다.
    - `109 Delist`: 현물 롱은 잔여 청산가치(`CashPerShare`, 기본 `0`)로 `Dr SettledCash(Quote) = qty × CashPerShare`, `Cr PositionCost(Quote) = totalCost`, `Dr/Cr RealizedPnL(Quote)` + `Dr TradingClearing(Base) / Cr PositionInventory(Base) = qty`로 종결합니다. 공매도 보유(`ShortInventory > 0`) 시에는 상환(`Cover`)과 동일하게 `SettlementShortSale` `PendingSettlement` 잔액을 우선 상계(`unsettledUsed`, FIFO 원자 차감)하고 잔여액은 `SettledCash`에서 차감해 `Dr ShortLiability(Quote) = shortBasis`, `Cr UnsettledCash(Quote) = unsettledUsed`, `Cr SettledCash(Quote) = settledUsed`, `Cr/Dr RealizedPnL(Quote) = shortBasis - qty × CashPerShare` + `Dr ShortInventory(Base) / Cr TradingClearing(Base) = qty`로 강제 종결하며, `LastBorrowAccrualUs[id]`를 삭제하고 적립된 `BorrowPayable`을 상계합니다.
    - `110 TenderProRata`: 기존 `special_ca.go` 규약에 따라 안분 매각 체결 수량 `acceptedQty`(KIS 멀티슬리브 `AllocationOverride != nil` 시 물리 GL 안분 총량 `GL_acc`를 청약 슬리브별 비례 `floor` 배분 후 잔여 정수주를 `accepted_s < tendered_s`인 슬리브에 UTF-8 `SleeveID` 오름차순으로 1주씩 배정해 `AllocationOverride.NewShares`로 주입 — `Σ accepted_s == GL_acc`, `SYSTEM` 미배정)를 **수수료 `0`, 즉시 `SettledCash` 정산**(`Price = CashPerShare`, 거래세 `tax = MulDivCeil(Proceeds, taxBps, 10000)` 적용: `Dr SettledCash(Quote) = Proceeds - tax`, `Dr TaxExpense(Quote) = tax`, `Cr PositionCost(Quote) = costBasis`, `Cr/Dr RealizedPnL(Quote) = Proceeds - costBasis` + 기초자산 감소 레그)으로 전기하고 미안분 수량은 보유를 유지합니다.
    - `111 AppraisalLock`: `GLSnapshot.LockedQty[key] += lockQty` 잠금만 갱신하며 현금·수량 이동 없이 빈 `[]JournalEntry`를 반환합니다. `runtime.Step` 사전 주문 검증과 `ledger.ApplyFill` 모두 현물 롱 매도 가능 수량을 `PositionInventory - LockedQty`로 제한하며, 이후 해당 종목에 `Split`/`ReverseSplit`/`CapitalReduction`이 발생하면 `LockedQty`를 `min(newQty, floor(locked × Num / Den))`로, `105 Spinoff`가 발생하면 `min(parentQty, floor(locked × (Den - Num) / Den))`로 비례 조정하고 `Delist` 시 `0`으로 해제합니다.
    - `112 AppraisalSettle`: `LockedQty` 해제 후 행사 수량 `settleQty`를 `110 TenderProRata`와 동일하게 **수수료 `0`, 즉시 `SettledCash` 정산**(`Price = CashPerShare`, 거래세 `TaxBps` 적용)으로 전기합니다.
  - **KRX 공매도 수명주기 (진입·담보·만기·기업행동·상환·대차수수료)**:
    - *진입*: `ListingSpec.AllowShort == false` 종목은 즉시 거부합니다. T+N & `FeeAsset == Quote` 시 `unsettledNet = max(0, Proceeds - Fee - Tax)`·`cashOverflow = max(0, Fee + Tax - Proceeds)`로 `Dr UnsettledCash(Quote) = unsettledNet`, `Dr FeeExpense(Quote, InstrumentID) = Fee`, `Dr TaxExpense(Quote, InstrumentID) = Tax`, `Cr SettledCash(Quote) = cashOverflow`, `Cr ShortLiability(Quote, InstrumentID) = Proceeds`(`RealizedPnL = 0`) 및 기초자산 레그 `Dr TradingClearing(Base) / Cr ShortInventory(Base, InstrumentID) = Qty`를 전기합니다. `ApplyFill`에서 `ShortInventory`가 `0 -> >0`으로 신규 개시되면 `LastBorrowAccrualUs[id] = req.AvailUs`를 초기화하고, `>0 -> 0`으로 전량 상환·청산되면 `delete(LastBorrowAccrualUs, id)`로 정리해 공매도 재진입 시 비보유 기간 소급 과금을 차단합니다.
    - *담보·만기·기업행동*: `CrossEquity`가 이미 공매도 시가평가액 100%(`ShortMV = ShortInventory × MarkPrice`)와 미지급 `BorrowPayable`을 차감합니다. 따라서 `margin_krx.go`는 개시증거금과 유지증거금을 분리해 계산합니다:
      - `InitialMargin`: 신규 진입 시 자기자본 증거금 `max(ShortLiability, ShortMV) × ListingSpec.ShortInitialMarginBps / 10000`을 적용합니다(예: `ShortInitialMarginBps = 5000` [50%], 현금 `100`으로 공매도 `100` 진입 시 `CrossEquity = 100`, `IM = 50`, `FreeMargin = 50 >= 0`; 명목 `2,000` 진입 시 `IM = 1000 > 100`이므로 `ErrInsufficientMargin` 거부해 과도한 레버리지를 차단합니다).
      - `MaintenanceMargin`: 보유 유지 시 초과 담보 요구액 `max(0, max(ShortLiability, ShortMV) × ListingSpec.ShortMaintenanceCollateralBps / 10000 - ShortMV)`을 적용해 100% `ShortMV`·`BorrowPayable` 이중 차감을 방지합니다.
      - `ListingSpec.ShortMaturityDays`(`[1, 365]` 범위 이탈 시 `ErrInvalidShortMaturity`; KRX 기본값 `90`일)를 강제하며, 공매도 로트 만기 시각은 달력일 기준 `ShortLot.MaturityAvailUs = cal.DayStartMicros(cal.TradingDateAt(availUs).AddDays(listing.ShortMaturityDays))`(`ApplyFill` 신규 공매도 및 `ApplyBootstrap` 기존 공매도 동일 적용)로 고정합니다. 보유 공매도 로트가 만기(`availUs >= lot.MaturityAvailUs`)에 도달하면 `SimulatedBacktest`에서는 만기일 종가(`TIFMOC`) `ReduceOnly` 강제 상환 주문을 자동 발행하고, `Online`에서는 `HaltManual` + `AlertSink` 경보를 발령해 운영자 상환/롤오버를 강제합니다. 공매도 보유(`ShortInventory > 0`) 중 12종 기업행동 전수 정책(`corp_validate.go`): `101 CashDividend`→PIL 지급, `102`–`104` 정수배(`(ShortInventory × Num) % Den == 0`)→`ShortLiability` 보존·`ShortInventory` 로트 `Num / Den` 조정(단주 발생 시 `ErrShortCorpActionConflict`), `105 Spinoff`·`106 CapitalReduction`·`107 RightsEntitlement`·`108 RightsExercise`→`ErrShortCorpActionConflict` fail-closed 거부(따라서 `Step 1`에서 공매도 종목 마크 왜곡 차단), `109 Delist`→강제 상환 종결, `110`–`112`→롱 전용 no-op으로 고정합니다.
    - *상환(Cover) & 대차수수료*: 상환 시 동일 `(SleeveID, Asset)`의 `SourceKind == SettlementShortSale`이고 `MaturityAvailUs <= coverSettlementMaturity`인 `PendingSettlement` 잔액 합계(`shortSaleUnsettledCash`)를 우선 상계합니다. `FeeAsset == Quote`이면 `totalCashOut = CoverCost + req.Fee`를, 그 외(`FeeAsset != Quote`)이면 `totalCashOut = CoverCost`를 기준으로 `unsettledUsed = min(totalCashOut, shortSaleUnsettledCash)`·`settledUsed = totalCashOut - unsettledUsed`를 산출하며(동일 `req.InstrumentID` FIFO 우선 차감 후 동일 `(SleeveID, Asset)` 잔여 `SettlementShortSale` 폴백; 강제 상환 시 `SettledCash < settledUsed`인 수수료 부족분은 `BorrowPayable` 적립으로 음수 `SettledCash` 방지), `Dr ShortLiability(Quote, InstrumentID) = ShortBasis`, `Cr UnsettledCash(Quote) = unsettledUsed`(해당 시), `Cr SettledCash(Quote) = settledUsed`, `Cr/Dr RealizedPnL(Quote, InstrumentID) = ShortBasis - CoverCost` + 수수료 레그(`FeeAsset == Quote` 시 `Dr FeeExpense(Quote) = req.Fee`를 위 `UnsettledCash`/`SettledCash` 출금에 합산, `FeeAsset != Quote` 시 `Dr FeeExpense(FeeAsset) / Cr SettledCash(FeeAsset)`) + 기초자산 레그 `Dr ShortInventory(Base, InstrumentID) / Cr TradingClearing(Base) = Qty`로 분개합니다. 일별 대차수수료(`ApplyBorrowFee`)는 `days = cal.TradingDateAt(availUs).DaysSince(cal.TradingDateAt(lastBorrowAccrualUs))` 기준 **`fee = MulDivCeil(max(ShortLiability, ShortInventory × MarkPrice), DefaultBorrowFeeBps × days, 10000 × 365)`**(`SettledOverride != nil`이면 오버라이드 값)로 산출합니다. `SettledCash >= fee`이면 `Dr BorrowExpense(Quote, InstrumentID) / Cr SettledCash(Quote) = fee`, `0 < SettledCash < fee`이면 `paid = SettledCash`·`unpaid = fee - paid`로 분할(`Dr BorrowExpense = fee`, `Cr SettledCash = paid`, `Cr BorrowPayable = unpaid`), `SettledCash <= 0`이면 전액 `Dr BorrowExpense / Cr BorrowPayable = fee`로 적립하고, 적립된 `BorrowPayable`은 다음 현금 유입·T+N 정산·상환 시 동일 `(Realm, SleeveID, AssetID)` 내 정규 `InstrumentID` UTF-8 오름차순으로 `Dr BorrowPayable / Cr SettledCash` 자동 상계합니다.
  - **선형 Perp (`MarginAsset == QuoteAsset`) 롱/숏 신규 진입·증액(scale-in)·청산·플립·펀딩 & 교차/격리 마진**:
    - *신규 진입 및 동방향 증액(scale-in) 증거금 증분(`deltaIM`)*: 체결 후 총 포지션 기준 `postTradeIM = MarginRule.InitialMargin(ctx)`(`req.MarkPrice` 기준)을 산출합니다. `MarginCross`는 기존 잠금 담보 이중 계상을 차단하기 위해 `deltaIM = max(0, postTradeIM - currentLockedCollateral)`만 추가 잠금합니다(신규 진입 시 `currentLockedCollateral == 0`이므로 `deltaIM == postTradeIM`). `MarginIsolated`는 `req.PostFillIsolatedLocked != nil`(거래소 `clearinghouseState` 대사 시 목표 절대 담보)이면 `deltaIM = *req.PostFillIsolatedLocked - currentLockedCollateral`을(양수=추가잠금, 음수=해제), `nil`(백테스트·온라인 WS 실시간 체결)이면 `deltaIM = max(0, postTradeIM - currentLockedCollateral)`을 사용합니다(온라인 WS 체결 직후 거래소 실제 담보 차액은 `clearinghouseState` 대사의 `isolated_collateral_adjusted` `LEDGER_EVENT`로 동기화해 Tier 4 어댑터의 Tier 1 내부 상태 의존 제거).
    - 롱 진입·증액: `deltaIM > 0`이면 `Dr LockedCollateral(MarginAsset, InstrumentID) / Cr SettledCash(MarginAsset) = deltaIM`(`MarginIsolated` `PostFillIsolatedLocked != nil`로 `deltaIM < 0`이면 역분개 `Dr SettledCash(MarginAsset) / Cr LockedCollateral(MarginAsset, InstrumentID) = -deltaIM`) + `Dr PerpLongNotional(MarginAsset, InstrumentID) / Cr PerpNotionalClearing(MarginAsset) = EntryNotional` + `Dr PositionInventory(Base, InstrumentID) / Cr TradingClearing(Base) = Qty` + 진입 수수료 `Dr FeeExpense(FeeAsset, InstrumentID) / Cr SettledCash(FeeAsset)`로 분개합니다(`MarginIsolated` 포함 진입 수수료는 `SettledCash`에서 별도 징수해 초기 담보 `LockedCollateral == InitialMargin` 훼손과 고레버리지 진입 직후 오청산을 방지합니다).
    - 숏 진입·증액: `deltaIM > 0`이면 `Dr LockedCollateral(MarginAsset, InstrumentID) / Cr SettledCash(MarginAsset) = deltaIM`(`deltaIM < 0`이면 역분개 `Dr SettledCash / Cr LockedCollateral = -deltaIM`) + `Dr PerpNotionalClearing(MarginAsset) / Cr PerpShortNotional(MarginAsset, InstrumentID) = EntryNotional` + `Dr TradingClearing(Base) / Cr ShortInventory(Base, InstrumentID) = Qty` + 진입 수수료 `Dr FeeExpense(FeeAsset, InstrumentID) / Cr SettledCash(FeeAsset)`로 분개합니다.
    - 청산·펀딩·마진 모드: 부분 청산 시 `PerpLongNotional`/`PerpShortNotional` 해제는 모두 수량 비례 `MulDivFloor`(전량 청산 시 잔액 전액 해제, WAEP 실현손익)로 고정하며, `LockedCollateral` 수량 비례 해제는 **`MarginCross` 전용**입니다. **펀딩률 부호 규약**: `FundingRate.Rate > 0`이면 롱 지급·숏 수취로 고정합니다(`cashflow = -SignedQty × MarkPrice × Rate`, `MulDivFloor`).
      - *교차마진 (`MarginCross`: `CEXCross`/`HyperliquidMargin`)*: `margin_cex_perp.go`는 `MarginTiers` 오름차순에서 `N <= MaxNotional`인 최초 일치 브래킷(마지막 구간 초과 시 최상위 브래킷; `N = |PositionQty + OrderDeltaQty| × MarkPrice`)을 선택해 `IM = (MaxLeverage > 0 ? max(MulDivCeil(N, ScaleInt128, MaxLeverage), MulDivCeil(N, IMRBps, 10000)) : MulDivCeil(N, IMRBps, 10000))`과 `MM = max(0, MulDivCeil(N, MMRBps, 10000) - MaintenanceAmount)`를 산출합니다. 부분 청산 시 `LockedCollateral`을 수량 비례 `MulDivFloor`(전량 청산 시 잔액 전액)로 `SettledCash(MarginAsset)`에 해제하고, 실현손익·펀딩·청산 수수료는 `SettledCash(MarginAsset)`↔`RealizedPnL`/`FundingPnL`/`FeeExpense`로 분개합니다. `SettledCash >= 0` 하한 없이 지급여력 불변식을 `CrossEquity >= CrossMaintenanceMargin`으로 고정하고, `PortfolioView.FreeMargin(realm, asset)`은 대기 현물 매수 주문의 담보 헤어컷 감소분 `OpenOrderSpotHaircutReserve`(비담보 현물 매수는 `spotBuyGrossReserve` 전액, 담보 현물 매수는 `MulDivCeil(spotBuyNotional, CollateralHaircutBps, 10000) + FeeReserve` 합산값을 `MarginQuery.ReservedCash`로 전달)를 차감해 `CrossEquity - LiveCrossInitialMarginRequired - ReservedIM - OpenOrderSpotHaircutReserve`로 산출합니다.
      - *격리마진 (`MarginIsolated`: HIP-3 `HyperliquidMargin`)*: 정적 `ListingSpec` 로드 시 `DefaultFeeAsset == MarginAsset`을 강제합니다. 런타임 체결(`FillPosting.FeeAsset`)이 거래소 리베이트·프로모션으로 `MarginAsset`과 다르게 유입되는 예외 시에는 `marginCloseFee = 0`으로 두고 `Dr FeeExpense(FeeAsset) / Cr SettledCash(FeeAsset) = req.Fee`만 별도 분개하며, 정상(`FeeAsset == MarginAsset`) 시에만 `marginCloseFee = req.Fee`로 산입해 이종통화 혼산 및 `ΣDebit != ΣCredit` 위반을 차단합니다.
        - *부분 청산(`closeQty < openQty`)*: 먼저 `netDelta = RealizedPnL - marginCloseFee`를 `LockedCollateral`에 가감(`postLocked = LockedCollateral + netDelta`, 수수료·실현손익 레그 전기)합니다. 이후 `SettledCash(MarginAsset)`↔`LockedCollateral` 이체액은 (a) `req.PostFillIsolatedLocked != nil`이면 목표 절대 담보 `*req.PostFillIsolatedLocked`에 맞추어 `cashTransferDelta = *req.PostFillIsolatedLocked - postLocked`(양수=추가잠금, 음수=해제 반환)를 적용하고, (b) `nil`이면 잔여 포지션 필요 담보 `remRequired = max(remainingIM, remainingMM) + max(0, -remainingUnrealizedPnL)` 초과분 `cashRelease = max(0, postLocked - remRequired)`만큼만 `Dr SettledCash / Cr LockedCollateral = cashRelease`로 반환합니다(단일 연속 수식으로 `LockedCollateral <= 0` ↔ `+1 ULP` 경계 불연속성과 채무초과 현금 유출 차단; `postLocked < 0` 일시 결손 허용).
        - *전량 청산(`closeQty == openQty`)*: `postLocked = LockedCollateral + RealizedPnL - marginCloseFee`를 산출합니다(`PostFillIsolatedLocked`는 전량 청산에서 `0` 또는 `nil`). `postLocked >= 0`이면 `SettledCash(MarginAsset)`로 전액 반환해 `LockedCollateral`을 0으로 종결하고(온라인 거래소 반환액과의 미세 반올림 차액은 후속 대사 `RoundingDust`/`RealizedPnL`로 조정하되 `LiquidationAdjustment`로 오분류하지 않음), `postLocked < 0`(실제 비소구 파산)이면 반환 `0` 및 초과 결손 `-postLocked`를 `Dr LockedCollateral / Cr LiquidationAdjustment = -postLocked`로 종결합니다.
          - **파산 연동**: `ApplyFill`이 실제 비소구 파산(`postLocked < 0`)으로 `> 0`인 `LiquidationAdjustment` 보전을 전기한 경우 `runtime.Step`은 반드시 `LiquidationCount++`, `BankruptRealms` 등록 및 `HaltLiquidation` 전이를 강제해 갭 하락 체결을 통한 P2 파산 게이트 우회를 차단합니다.
        - *펀딩·담보 조정 및 강제청산 책임 경계*: 보유 중 펀딩·`FeeAsset == MarginAsset` 청산 수수료는 해당 종목의 `LockedCollateral(MarginAsset, InstrumentID)`에 직접 가감하며, 명시적 격리 담보 추가/회수 및 온라인 `clearinghouseState` 담보 동기화는 `ApplyIsolatedCollateral`(`Dr LockedCollateral / Cr SettledCash`, 백테스트 수동 회수는 사후 담보 `>= InitialMargin` 범위 내 역분개)로 전표화합니다. 부분 청산·음수 펀딩 이후 `LockedCollateral < 0` 또는 `LockedCollateral + UnrealizedPnL < PositionMaintenanceMargin` 감지 시, **`cfg.Mode == RunModeSimulatedBacktest`에서만** `internal/runtime.Step`이 `st.lastMarks[id]` 기준 `MarginEngine`으로 동일 스텝 내 `ApplyLiquidation`을 연쇄 호출해 잔여 순자산 하한 `0` 클램프 및 보험기금 보전으로 종결합니다. **`cfg.Mode ∈ {RunModeOnline, RunModeForensicReplay}`에서는 거래소 `FactLiquidationOrADL` 수신 시에만 `ApplyLiquidation`을 전기**하고, 로컬 유지증거금 미달 감지 시에는 `Halt` + `AlertSink` + 거래소 대사만 트리거해 거래소 포지션과의 로컬 괴리를 차단합니다.
        - 지급여력 불변식은 종목별 `LockedCollateral(MarginAsset, InstrumentID) + UnrealizedPnL(InstrumentID) >= PositionMaintenanceMargin(InstrumentID)`을 독립 평가합니다.
      - **단일 체결 2-레그 플립(Long↔Short, Phase 1 동결)**: (1) 기존 잔여 수량 `closeQty = openQty` 전량 청산 레그와 (2) 초과 수량 `openNewQty = req.Qty - closeQty` 신규 반대 진입 레그 두 분개로 분리해 전기합니다. 수수료는 `closeFee = MulDivFloor(req.Fee, closeQty, req.Qty)`, `openFee = req.Fee - closeFee`로 분할합니다(`MarginIsolated`에서 `FeeAsset == MarginAsset`일 때 `closeFee`는 레그 1 `LockedCollateral`에서, `openFee`는 레그 2 `SettledCash`에서 각각 차감). `MarginIsolated` 레그 1은 기존 포지션을 전량 청산(`LockedCollateral -> 0`)하고, 레그 2는 `req.PostFillIsolatedLocked != nil`이면 목표 절대 담보 `*req.PostFillIsolatedLocked`를(`nil`이면 신규 포지션 `InitialMargin`) `SettledCash`에서 `LockedCollateral`로 잠급니다. 이로써 Tier 4 어댑터가 Tier 1 내부 분할 상태를 알지 못해도 신규 반대 포지션 `LockedCollateral`이 거래소 스냅샷과 0-ULP로 일치합니다.
  - **FX 환전(`ApplyFX`)**: 수취액 `ToAmount = MulDivFloor(req.FromAmount, req.Rate, fixed.ScaleInt128)`을 산출하고 `FromAsset` 출금(`Dr FXTranslation(FromAsset) / Cr SettledCash(FromAsset) = req.FromAmount`)과 `ToAsset` 입금(`Dr SettledCash(ToAsset) / Cr FXTranslation(ToAsset) = ToAmount`)을 분리 분개합니다. 수수료(`req.Fee > 0`)는 `req.FeeAsset == ToAsset`을 포함해 항상 별도 비음수 레그 `Dr FeeExpense(FeeAsset) / Cr SettledCash(FeeAsset) = req.Fee`로 전기해 `req.Fee > ToAmount`에서도 음수 `Debit` 없이 자산별 `ΣDebit == ΣCredit`을 O(1) 보존합니다.
- **검증 전략**: 프로덕션 `internal/ledger`는 매 전표 checked `Int128` 덧셈으로 자산별 `ΣDebit == ΣCredit`과 `|RoundingDust| <= 1 ULP`를 O(1) 검증합니다(`math/big.Rat` 오라클은 `FuzzInt128MulDivMatchesBigRat`·`FuzzDoubleEntryConservation` 상시 검증).
- **강제청산/ADL 분개 템플릿(`ApplyLiquidation`, `ApplyInsuranceClearance`) 및 정지**: `MarginEngine`(Mark/Oracle Price 기준)이 유지증거금 미달·강제청산/ADL을 기록하면 1:1 격리 마진/파생 `Realm`([D6](#resolved-design-decisions))의 단일 활성 슬리브·`LiquidationAdjustment`에 손실 전액을 귀속하고 즉시 `Halt`(`HaltLiquidation`)로 전환합니다:
  - *현물/KRX 공매도 유지증거금 강제청산(`MarketType != "perp" && ShortInventory > 0`)*: `req.InsuranceCredit != 0`은 에러 거부합니다. 상환(`Cover`)과 동일하게 `SettlementShortSale` `PendingSettlement` 잔액을 우선 상계(`unsettledUsed`, FIFO 원자 차감)하고 잔여액은 `SettledCash`에서 차감해 `Dr ShortLiability(Quote) = shortBasis`, `Cr UnsettledCash(Quote) = unsettledUsed`, `Cr SettledCash(Quote) = settledUsed`, `Dr FeeExpense(FeeAsset) / Cr SettledCash(FeeAsset) = req.Fee`, 청산 손익 `Dr/Cr LiquidationAdjustment(Quote) = ExecPrice × CloseQty - shortBasis`, `Dr ShortInventory(Base) / Cr TradingClearing(Base) = CloseQty`를 전기하며 적립된 `BorrowPayable`을 상계합니다. 청산 결과 `SettledCash < 0` 결손이 남으면 보유 현물 롱을 정규 `InstrumentID` 오름차순으로 마크가 청산해 충당하고, 충당 후에도 `AccountEquity <= 0`이면 해당 `Realm`을 `BankruptRealms`에 등록하고 `HaltLiquidation`을 래치합니다.
  - *선형 Perp 공통 포지션·명목 해제*: `CloseQty` 비례(`전량 시 잔액 전액`)로 `PerpLongNotional`/`PerpShortNotional` ↔ `PerpNotionalClearing` 및 `PositionInventory`/`ShortInventory` ↔ `TradingClearing`을 역분개하고, 청산 손익 `liqPnL = signedQtySign × (ExecPrice - WAEP) × CloseQty`와 청산 수수료 `req.Fee`를 산출합니다.
  - *선형 Perp `MarginCross`*: 개별 `ApplyLiquidation`에서는 **`req.InsuranceCredit == 0`을 강제**(0이 아니면 에러)합니다. `LockedCollateral` 해제분 `releaseIM = (full ? LockedCollateral : MulDivFloor(LockedCollateral, CloseQty, openQty))`을 `Dr SettledCash / Cr LockedCollateral = releaseIM`, 수수료를 `Dr FeeExpense / Cr SettledCash = req.Fee`, 청산 손익을 `liqPnL < 0` 시 `Dr LiquidationAdjustment / Cr SettledCash = -liqPnL`(이익 시 역분개)로 전기합니다. **교차마진 파산 보전 순서**: 시뮬레이션에서 해당 `Realm`의 모든 `MarginCross` Perp 청산 후에도 `CrossAccountEquity < 0`이면, (1) `BNB` 수수료 풀을 제외한 해당 `Realm`의 모든 현물 롱 포지션을 현재 `MarkPrice`로 전량 청산하고, (2) 양(+)의 잔여 교차 통화 현금을 현재 `FXRate`(`Fee = 0`, `ApplyFX`)로 결손 통화에 상계 환전한 뒤, (3) 최종 잔여 `SettledCash(Asset) < 0`인 각 결손 자산별로 `ApplyInsuranceClearance`(`Dr SettledCash(Asset) / Cr LiquidationAdjustment(Asset) = -SettledCash`)를 1회씩 호출합니다(파산 계좌에 음수 현금과 양수 타 통화·현물 담보가 공존해 가공 유휴이자·재파산이 발생하는 결함을 차단).
  - *선형 Perp `MarginIsolated`*: `req.FeeAsset == MarginAsset`이면 `marginLiqFee = req.Fee`를 `Dr FeeExpense / Cr LockedCollateral = req.Fee`로 전기하고, `req.FeeAsset != MarginAsset` 예외 시에는 `ApplyFill`과 동일하게 `marginLiqFee = 0`으로 두고 `Dr FeeExpense(FeeAsset) / Cr SettledCash(FeeAsset) = req.Fee`만 별도 분개합니다. 이어 청산 손익 `Dr/Cr LiquidationAdjustment` ↔ `LockedCollateral`을 적용합니다. 부분 청산은 `req.PostFillIsolatedLocked != nil`이면 해당 목표 절대 담보에 맞추어 이체액을 산출하고, `nil`이면 `req.MarkPrice` 기준 잔여 필요 담보(`remRequired = max(remainingIM, remainingMM) + max(0, -remainingUnrealizedPnL)`) 초과분만 `SettledCash`로 반환합니다. 전량 청산은 완료 시 **`LockedCollateral == 0` 불변식**을 강제합니다: 잔여 `LockedCollateral > 0`이면 `Dr SettledCash / Cr LockedCollateral`으로 반환하고, `LockedCollateral < 0`이면 `SimulatedBacktest`(`req.InsuranceCredit == 0` 강제)에서는 `insurance = -LockedCollateral`을 자동 산출해 `Dr LockedCollateral / Cr LiquidationAdjustment = insurance`로 종결합니다. `Online`/`ForensicReplay`에서 전기 전 잔액 `preCreditLocked < 0`이고 `req.InsuranceCredit > 0`이 제공된 경우 `Dr LockedCollateral / Cr LiquidationAdjustment = req.InsuranceCredit`를 전기한 뒤 잔여 `diff = LockedCollateral`(`== preCreditLocked + req.InsuranceCredit`)을 점검해 `|diff| <= 1 ULP`이면 `RoundingDust`로 상계하고, `diff < -1 ULP`이면 잔여 결손 `-diff`를 `LiquidationAdjustment`로, `diff > 1 ULP`이면 초과분 `diff`를 `SettledCash` 반환으로 정리해 0수량 포지션에 비-0 고아 `LockedCollateral`이 남지 않도록 보장합니다(Tier 1 `internal/ledger.ApplyLiquidation`은 전표만 방출하며 `|diff| > 1 ULP` 감지에 따른 `AlertSink` 경보는 Tier 3 `internal/execution`이 발행; `req.InsuranceCredit == 0` 미제공 시 `-preCreditLocked` 폴백).

### 5. 단일 리듀서 런타임, 핵심 인터페이스, 듀얼 실행 프로토콜 및 시계 분리

#### 5.1 순수 결정론적 Core Reducer & Phase 1 동결 API (`internal/runtime`)

Tier 1 `internal/runtime`은 백테스트·모의·실거래가 공유하는 단일 순수 리듀서 계약(`RunMode`, `IntentAction`, `OrderFSMEvent`, `Strategy`, `PortfolioView`, `RuntimeState`, `Step`, `Run`)을 Phase 1에 동결합니다.

```go
package runtime

type RunMode uint8
const (
    RunModeSimulatedBacktest RunMode = iota
    RunModeForensicReplay
    RunModeOnline
)
type IntentAction uint8 // encoding.TextMarshaler / TextUnmarshaler: "submit" | "cancel"
const (
    IntentSubmit IntentAction = iota
    IntentCancel
)
type OrderFSMEvent uint8
const (
    FSMEvOrderDispatched OrderFSMEvent = iota
    FSMEvExternalOrderSubmitted
    FSMEvOrderBroadcastAccepted
    FSMEvCancelBroadcastAccepted
    FSMEvOrderAck
    FSMEvOrderReject
    FSMEvPartialFill
    FSMEvFullFill
    FSMEvCancelRequested
    FSMEvCancelDispatched
    FSMEvCancelConfirmed
    FSMEvOrderCancelReject
    FSMEvSubmitTimeout
    FSMEvCancelTimeout
    FSMEvQueryWorking
    FSMEvQueryFilled
    FSMEvQueryCanceled
    FSMEvQueryRejected
    FSMEvQueryNotFound
)
var (
    ErrIllegalTransition        = errors.New("runtime: illegal order state transition")
    ErrUnknownRiskControlReason = errors.New("runtime: unknown risk control reason code")
)
type CancelReason string
const (
    CancelReasonCorpAction       CancelReason = "corp_action"
    CancelReasonLiquidation      CancelReason = "liquidation"
    CancelReasonInsufficientCash CancelReason = "insufficient_cash"
    CancelReasonExpired          CancelReason = "expired"
    CancelReasonPostOnlyCross    CancelReason = "post_only_cross"
)
type Hash32 [32]byte // encoding.TextMarshaler / TextUnmarshaler: 소문자 64-hex JSON 직렬화(snapshot.json 정합)

type BoundIntent struct {
    ClientOrderID string `json:"client_order_id"`
    Intent        Intent `json:"intent"`
}

type RejectEvent struct {
    ReasonCode  string
    Correlation spec.CorrelationEnvelope
}

type StepOutput struct {
    Intents     []BoundIntent
    Journal     []ledger.JournalEntry
    Rejects     []RejectEvent
    RollingHash Hash32
    Halted      bool
}

type MarkSnapshot = ledger.MarkQuote // Tier 1(internal/ledger) 방향별 호가·신선도 스냅샷 별칭(Price/TsUtcUs + Bid/Ask 가격·시각)
type FXSnapshot struct { Rate fixed.Int128 `json:"rate"`; TsUtcUs int64 `json:"ts_utc_us"` }
type DailyPnLBaseline struct {
    RolloverDate             string       `json:"rollover_date"`
    RolloverTsUtcUs          int64        `json:"rollover_ts_utc_us"`
    EquityRollover           fixed.Int128 `json:"equity_rollover"`
    NetExternalCashFlowToday fixed.Int128 `json:"net_external_cashflow_today"`
    DailyLossBreached        bool         `json:"daily_loss_breached"`
}
type AppliedFillRecord struct {
    FillIDs      []string `json:"fill_ids"`
    VenueOrderID string   `json:"venue_order_id,omitempty"` // StateFilled 종결 주문의 기귀속 거래소 주문번호(KIS 미귀속 대사 제외 필터용, 14d 보존)
    TerminalAtUs int64    `json:"terminal_at_us"`
}
type HaltReasonMask uint16
const (
    HaltReconcileUnknown HaltReasonMask = 1 << iota // Step 2 일시 승격(ControlSourceReconcile 단독 해제 허용)
    HaltDailyLoss                                   // 일일 손실 한도 도달(daily_rollover 또는 Operator 해제)
    HaltLiquidation                                 // 강제청산/ADL 정지(Operator 해제 전용)
    HaltCapitalCap                                  // 외부 입금 자본 상한 초과(Operator 해제 전용)
    HaltCoordEscalated                              // Coordinator 에스컬레이션 래치(Operator 해제 전용)
    HaltManual                                      // 수동/일반 Halt(Operator 해제 전용)
    HaltClockDrift                                  // 시계 드리프트/논스 윈도우 이탈(Operator 해제 전용)
)
type FactWatermark struct {
    LastAvailUs        int64    `json:"last_avail_us"`
    SeenDiscriminators []string `json:"seen_discriminators,omitempty"` // LastAvailUs 동일 시각 기처리 팩트 판별자 집합(동일 시각 다중 Series/Disclosure/CorpAction 유실 방지)
}
type StateSnapshot struct {
    InternedInstruments         []spec.InternedInstrument                                `json:"interned_instruments"`
    Accounts                    map[spec.Realm]ledger.GLSnapshot                         `json:"accounts"`
    WorkingOrders               map[string]WorkingOrderView                              `json:"working_orders"`
    RecentlyTerminalOrders      map[string]WorkingOrderView                              `json:"recently_terminal_orders"` // StateCanceled/StateFilled/StateRejected 보존(지연 WS·HTTP 레이스 및 KIS 미귀속 제외 필터용)
    AppliedFillIDs              map[string]AppliedFillRecord                             `json:"applied_fill_ids"`
    AppliedLedgerEventIDs       map[spec.Realm]map[string]int64                          `json:"applied_ledger_event_ids"` // Realm별 VenueEventID -> AvailUs(멀티-Realm 간 ID 충돌 차단; 컴팩션 시 각 Realm r의 LedgerPruneWatermarkUs[r] 미만 프루닝)
    LedgerPruneWatermarkUs      map[spec.Realm]int64                                     `json:"ledger_prune_watermark_us"` // compaction_prune 시 단조 갱신(C0~C1 크래시 시 프루닝된 과거 원장 이벤트 재주입 차단)
    DailyBaselines              map[spec.Realm]DailyPnLBaseline                          `json:"daily_pnl_baselines"`
    DecisionSeq                 uint64                                                   `json:"decision_seq"`
    ExternalOrderSeq            uint64                                                   `json:"external_order_seq"` // 대역외 FactExternalOrderSubmitted 결정론적 ClientOrderID 단조 시퀀스
    LastIngestSeq               uint64                                                   `json:"last_ingest_seq"`
    LastAvailUs                 int64                                                    `json:"last_avail_us"`
    LastFactAvailUsByInstrument map[spec.InstrumentID]map[timeline.FactKind]FactWatermark `json:"last_fact_avail_us_by_instrument"`
    LastCausalHorizonUs         map[spec.VenueID]int64                                   `json:"last_causal_horizon_us"`
    LastMarks                   map[spec.InstrumentID]MarkSnapshot                `json:"last_marks"`
    LastFX                      map[string]FXSnapshot                             `json:"last_fx"`
    StrategySnapshot            []byte                                            `json:"strategy_snapshot_b64"`
    HaltedRealms                map[spec.Realm]bool                               `json:"halted_realms"`
    HaltReasons                 map[spec.Realm]HaltReasonMask                     `json:"halt_reasons"`
    HaltEpoch                   uint64                                            `json:"halt_epoch"`
    RollingHash                 Hash32                                            `json:"rolling_hash"`
}

type PortfolioView interface {
    spec.InstrumentInterner // 시점 제한 ObservedInterner 주입(미관측 미래 키 은폐)
    DefaultRealm() spec.Realm
    Realms() []spec.Realm // 정규 사전순 정렬
    RealmForInstrument(id spec.InstrumentID) (spec.Realm, bool)
    Cash(realm spec.Realm, asset spec.AssetID) fixed.Int128
    UnsettledCash(realm spec.Realm, asset spec.AssetID) fixed.Int128
    LockedCollateral(realm spec.Realm, asset spec.AssetID) fixed.Int128
    FreeMargin(realm spec.Realm, asset spec.AssetID) (fixed.Int128, error)
    Equity(realm spec.Realm, quoteAsset spec.AssetID) (fixed.Int128, error)
    HeldInstruments(realm spec.Realm) []spec.InstrumentID
    MarkPrice(id spec.InstrumentID) (price fixed.Int128, availUs int64, ok bool)
    Position(realm spec.Realm, id spec.InstrumentID) PositionSnapshot
    WorkingOrders(realm spec.Realm, id spec.InstrumentID) []WorkingOrderView
}

type Strategy interface {
    OnFact(ev timeline.Causal[timeline.Fact], view PortfolioView) error
    OnDecision(availUs int64, view PortfolioView) ([]Intent, error) // 타임스탬프/배리어당 1회 호출(횡단면·멀티레그 동시 평가)
    OnWarmupFact(ev timeline.Causal[timeline.Fact], view PortfolioView) error
    Ready() bool
    CanonicalSpec() string
    Snapshot() ([]byte, error)
    Restore(data []byte) error
}

type PositionSnapshot struct {
    Realm        spec.Realm
    InstrumentID spec.InstrumentID
    NetQty       fixed.Int128
    AvgEntry     fixed.Int128
    Unrealized   fixed.Int128
}

type WorkingOrderView struct {
    ClientOrderID          string             `json:"client_order_id"`
    VenueOrderID           string             `json:"venue_order_id"`
    Realm                  spec.Realm         `json:"realm"`
    SleeveID               string             `json:"sleeve_id"`
    InstrumentID           spec.InstrumentID  `json:"instrument_id"`
    Side                   spec.Side          `json:"side"`
    OrderType              spec.OrderType     `json:"order_type"`
    TIF                    spec.TimeInForce   `json:"tif"`
    State                  spec.OrderState    `json:"state"`
    Qty                    fixed.Int128       `json:"qty"`
    FilledQty              fixed.Int128       `json:"filled_qty"`
    ReconciledCumFilledQty fixed.Int128       `json:"reconciled_cum_filled_qty"`
    CumFillNotional        fixed.Int128       `json:"cum_fill_notional"`
    CumFee                 fixed.Int128       `json:"cum_fee"`
    CumTax                 fixed.Int128       `json:"cum_tax"`
    LimitPrice             fixed.Int128       `json:"limit_price"`
    StopPrice              fixed.Int128       `json:"stop_price"`
    ReduceOnly             bool               `json:"reduce_only"`
    LocateID               string             `json:"locate_id,omitempty"` // 온라인 AllowShort 공매도 대차 확인 ID 보존(PRE_SUBMIT·스냅샷·재기동 경계)
    CancelRequested        bool               `json:"cancel_requested"`
    CancelSticky           bool               `json:"cancel_sticky,omitempty"` // KillSwitch/Coordinator/EmergencyFlatten/PositionRiskRule 필수 취소 래치(OrderCancelReject 시 CancelRequested 유지; 종결 시 해제)
    NotFoundCount          int                `json:"not_found_count"`
    SubmittedAtUs          int64              `json:"submitted_at_us"`
    ExpiresAfterMs         uint64             `json:"expires_after_ms"`
    TerminalAtUs           int64              `json:"terminal_at_us"`
}

type TelemetrySink interface {
    OnStep(availUs int64, hash Hash32, isDecision, hasStateMutation bool)
    OnJournal(entry ledger.JournalEntry)
    OnReject(reasonCode string, env spec.CorrelationEnvelope)
}

type Intent struct {
    IntentID            string            `json:"intent_id"`
    Action              IntentAction      `json:"action"` // IntentSubmit("submit", 기본) | IntentCancel("cancel")
    TargetClientOrderID string            `json:"target_client_order_id,omitempty"`
    Realm               spec.Realm        `json:"realm"`
    SleeveID            string            `json:"sleeve_id,omitempty"` // 미지정("") 시 RunConfig.DefaultSleeveID 바인딩
    InstrumentID        spec.InstrumentID `json:"instrument_id"`
    Side                spec.Side         `json:"side"`
    OrderType           spec.OrderType    `json:"order_type"`
    TIF                 spec.TimeInForce  `json:"tif"`
    Qty                 fixed.Int128      `json:"qty"`
    LimitPrice          fixed.Int128      `json:"limit_price,omitempty"`
    StopPrice           fixed.Int128      `json:"stop_price,omitempty"`
    ReduceOnly          bool              `json:"reduce_only,omitempty"`
    LocateID            string            `json:"locate_id,omitempty"`
}

// Phase 1 동결 API: Phase 2a internal/execution/reducer_live.go가 무수정 호스팅(D9)
// RuntimeState 내부 필드는 모두 비공개 소문자(workingOrders, lastMarks, haltReasons, lastCausalHorizonUs, rollingHash 등)로 두어 공개 게터와 이름 충돌 방지
func NewRuntimeState(cfg RunConfig, s Strategy) (*RuntimeState, error)
func (st *RuntimeState) Snapshot() (StateSnapshot, error)
func (st *RuntimeState) Restore(snap StateSnapshot) error
func (st *RuntimeState) HaltEpoch() uint64
func (st *RuntimeState) IsHalted(realm spec.Realm) bool
func (st *RuntimeState) HaltReasons(realm spec.Realm) HaltReasonMask
func (st *RuntimeState) DailyPnLBaseline(realm spec.Realm) DailyPnLBaseline
func (st *RuntimeState) Order(clientOrderID string) (WorkingOrderView, bool)                  // 활성 workingOrders 경량 단건 조회
func (st *RuntimeState) OrderIncludingTerminal(clientOrderID string) (WorkingOrderView, bool) // workingOrders ∪ recentlyTerminalOrders 조회(WAL 사전 dry-run용)
func (st *RuntimeState) WorkingOrders() []WorkingOrderView                                    // 비종결 주문 스냅샷(Step 2·SleeveGuard·Coordinator용)
func (st *RuntimeState) HasAppliedFill(clientOrderID, venueFillID string) bool                // 체결 중복 사전 조회
func (st *RuntimeState) HasAppliedLedgerEvent(realm spec.Realm, venueEventID string) bool     // Realm 범위 원장 이벤트 중복 사전 조회
func (st *RuntimeState) LastAvailUs() int64
func (st *RuntimeState) DecisionSeq() uint64
func (st *RuntimeState) ExternalOrderSeq() uint64 // PRE_SUBMIT 직전 대역외 ClientOrderID 선행 도출용 단조 시퀀스
func DeriveExternalClientOrderID(realm spec.Realm, sleeveID string, seq uint64) string        // hex(SHA-256("external", realm, sleeveID, seq)[:16])
func (st *RuntimeState) View() PortfolioView                           // 경량 포트폴리오 읽기 뷰
func (st *RuntimeState) LastMarks() map[spec.InstrumentID]MarkSnapshot // 최신 마크가 읽기 사본
func (st *RuntimeState) LastFX() map[string]FXSnapshot                 // 최신 FX 스냅샷 읽기 사본(킬스위치 신선도·자본 상한·Coordinator 환산용)
func (st *RuntimeState) Account(realm spec.Realm) (*ledger.GLControl, bool)
// pruneHistory와 setMarkAndFX는 비공개로 유지하며 반드시 Step(st, compaction_prune / reconcile_mark_snapshot) 경유로만 실행해 WAL 우회·RollingHash 괴리 차단
// 원시 timeline.Fact를 받아 내부 st.lastCausalHorizonUs로 EffectiveAvailUs 산출 후 timeline.SealFact로 봉인해 Strategy에 전달
func Step(st *RuntimeState, f timeline.Fact) (StepOutput, error)
// 정본 순수 FSM 전이 함수(Phase 1 Tier 1 단일 소유 → Phase 2a/3b Tier 3 internal/execution 하향 호출)
// changed == false는 멱등 noop(상태 불변), changed == true는 상태 전이 또는 CancelRequested 래치 갱신
func ApplyTransition(protocol spec.ProtocolClass, cur spec.OrderState, ev OrderFSMEvent, filledQty fixed.Int128) (next spec.OrderState, changed bool, err error)

type RunConfig struct {
    Mode                     RunMode // RunModeSimulatedBacktest | RunModeForensicReplay | RunModeOnline
    Registry                 *spec.Registry
    Interner                 spec.InstrumentInterner
    DefaultRealm             spec.Realm
    DefaultSleeveID          string // 단일 슬리브 기본값; Phase 2a KIS 멀티슬리브는 슬리브별 고유 SleeveID 설정으로 ClientOrderID 충돌 차단
    InstrumentRealms         map[spec.InstrumentID]spec.Realm // 다중 Realm 종목 라우팅(PortfolioView.RealmForInstrument 공급)
    InitialCapital           map[spec.Realm]map[spec.AssetID]fixed.Int128
    ReportingCurrency        spec.AssetID
    BarInterval              string // "1m"|"5m"|"15m"|"1h"|"1d" (기본 "1d"; SimulatedBacktest 24x7 최소 신선도 하한 2×bar_interval 및 ValidateRunConfig용)
    EvalReturnInterval       spec.ReturnInterval
    FillDelayBars            int
    CostStressMultiplier     int
    LiquidityPolicy          spec.LiquidityPolicy
    MaxParticipationBps      fixed.Bps
    AssetSpecProvider        spec.AssetSpecProvider       // 선택(Phase 3a): NewRuntimeState에서 ValidateRunConfig(BarInterval, FillDelayBars) 사전 검증 및 규칙 공급
    PreTradeRules            []spec.PreTradeRiskRule
    PositionRiskRules        []spec.PositionRiskRule      // 선택 훅(Phase 3a tokenizedspec 폐장 전 보유 포지션 자동 ReduceOnly 축소)
    MarginRules              map[spec.VenueID]spec.MarginRule // 거래소별 마진 규칙 오버라이드(미등록 VenueID는 internal/ledger 기본 규칙 사용)
    PrefixHashCutoffUs       int64
    StopAfterExtraTimestamps int
    TelemetrySink            TelemetrySink
}

type HashCheckpoint struct {
    AvailUs          int64
    Hash             Hash32
    IsDecision       bool
    HasStateMutation bool // len(Intents) > 0 || len(Journal) > 0 || Halted (P1 16개 우선 컷오프 선정용)
}

type UnderlyingPnL struct {
    UnderlyingCode             string
    RealizedNetPnL             fixed.Int128
    FundingAndDiv              fixed.Int128
    EndOpenMTMPnL              fixed.Int128
    NetCashFlowRFInt           fixed.Int128
    MaxEpisodePnL              fixed.Int128
    MaxEpisodeNetCashFlowRFInt fixed.Int128
}

type TerminalPositionMark struct {
    Realm                     spec.Realm
    InstrumentID              spec.InstrumentID
    Qty                       fixed.Int128
    LastMarkAvailUs           int64
    VerifiedRaw               bool
    ZeroBasisEntitlement      bool
    GrantAvailUs              int64
    UnderlyingInstrumentID    spec.InstrumentID // 신주인수권 등 파생 권리 보유 시 기초자산 ID(w2_rights_mark_test.go 검증용)
    UnderlyingLastMarkAvailUs int64             // 기초자산 최종 마크 관측 시각(기초자산 매도 후에도 보존)
}

type RunResult struct {
    EquityCurve                []timeline.EquityPoint // Tier 0 internal/timeline.EquityPoint{AvailUs int64; Equity, RFBenchmark fixed.Int128} 공용(EVAL-->RUN 역의존 제거)
    UnderlyingPnL              map[string]UnderlyingPnL
    PrefixCheckpoints          []HashCheckpoint
    PrefixRollingHash          Hash32
    RunEndAvailUs              int64
    SentOrderCount             int
    TradeCount                 int          // 청산 체결 건수(부분 청산 포함 closeQty > 0인 청산 레그당 1건)
    WinningTradeCount          int          // 해당 청산 레그의 비례 수수료·거래세 차감 후 순실현손익 > 0인 건수
    FillCount                  int
    TotalFillNotionalReporting fixed.Int128 // ReportingCurrency 환산 Σ |FillNotional|(BetaAuditMetrics.Turnover 산출용)
    FirstFillUs                int64
    RejectedCount              int
    RejectReasonCounts         map[string]int
    AllFillsVerifiedRaw        bool
    ConservationOK             bool
    ConservationErr            string
    LiquidationCount           int
    BankruptRealms             []spec.Realm
    TerminalOpenPositions      []TerminalPositionMark
    RollingHash                Hash32
}

type FactSource interface {
    Next() (timeline.Fact, bool)
    Err() error
    Close() error
}

func Run(ctx context.Context, cfg RunConfig, src FactSource, s Strategy) (RunResult, error)
```

- `RuntimeState`는 비공개 내부 필드(`accounts`, `haltedRealms`, `haltReasons`, `workingOrders`, `recentlyTerminalOrders`, `lastMarks`, `lastCausalHorizonUs`, `rollingHash` 등 — 공개 게터와 충돌 없음)로 물리 거래소 계좌 경계별 `GLControl`(계좌별 독립 `MarginEngine`·강제청산 평가로 **NG6** 강제)과 주입된 `[]spec.PreTradeRiskRule`(Phase 1 기본 검사기, Phase 3a `internal/tokenizedspec` 추가 주입 — `internal/runtime` 무변경)을 보유하며, 내부 핫패스 마크가 테이블은 `InstrumentKey uint32` 밀집 슬라이스(`[]MarkSnapshot`)로 인덱싱해 `0 allocs/op`를 유지합니다. 활성 주문이 존재하는 동일 `(Realm, InstrumentID, Side)`의 중복 `IntentSubmit`과 `VenueSpec.AllowedTIFs` 외 TIF 주문은 차단하며, 단일 `OnDecision`이 복수 `Intent`를 반환할 때는 `st.workingOrders`를 미리 변경하지 않고 **`Step` 내부 임시(ephemeral) per-step `(Realm, InstrumentID, Side)` 집합과 현금·IM 예약 누적기**로 동일 배치 내 중복·잔고 초과를 차단합니다. 킬스위치(`st.haltReasons[realm] != 0 || st.dailyBaselines[realm].DailyLossBreached`) 상태에서는 전략 `OnDecision`의 신규 리스크 증가 `IntentSubmit`만 차단하며, **`IntentCancel`과 모든 대역외 `FactExternalOrderSubmitted(ReduceOnly == true)`(비상 청산·`CoordDeleveraging`·`CoordNeutralizing`)는 허용**합니다.
- **결정론적 `ClientOrderID` 도출, WAL-First 비선행 변경 원칙 & 논리적 거부 vs 디스크 I/O 실패 분리**:
  - `Step`은 매 의사결정 배리어마다 단조 증가하고 `StateSnapshot`에 영속화되는 `DecisionSeq`와 대역외 주문용 `ExternalOrderSeq`를 분리 관리합니다(`SimulatedBacktest`·`package parangsae` 인메모리 실행의 `IngestSeq == 0` 충돌 차단). `Intent.SleeveID == ""`이면 `RunConfig.DefaultSleeveID`를 바인딩합니다. 이어 전략 `Action == IntentSubmit`에는 `ClientOrderID = hex(SHA-256("intent", Realm, SleeveID, DecisionSeq, intentIdx)[:16])`를, `Action == IntentCancel`에는 `Intent.TargetClientOrderID`를 산출해 `StepOutput.Intents`로만 반환하며, 대역외 `FactExternalOrderSubmitted`(`emergency-flatten`·`CoordDeleveraging`·`CoordNeutralizing` 재시도 포함)는 `ExternalOrderSeq`를 단조 증가시켜 `hex(SHA-256("external", Realm, SleeveID, ExternalOrderSeq)[:16])`로 네임스페이스 충돌 없이 도출합니다(소문자 32-hex; Binance `<= 36`자 ASCII와 Hyperliquid 128-bit `cloid`[`"0x"` 접두사 부여·제거] 충족, KIS는 `internal/venue/kis`와 통합 WAL에서 `ClientOrderID ↔ "<KRX_FWDG_ORD_ORGNO>:<ODNO>"` 매핑 유지). **`Step` 호출 시점에 `WorkingOrders`를 미리 변경하거나 전이시키지 않습니다.**
  - `WorkingOrders` 전이는 `PRE_SUBMIT` WAL `Flush + fsync` 확정 이후 주입되는 `timeline.FactOrderDispatched` 및 브로드캐스트 수락 팩트(`OrderBroadcastAccepted`/`CancelBroadcastAccepted`)에 의해서만 수행됩니다. 논리적 사전 거부(`SleeveGuard`/`KillSwitch`/`Coordinator`)는 `RiskControlEvent` + 신규 주문(`StateNone`)에는 합성 `OrderReject`, 활성 주문 취소에는 합성 `OrderCancelReject`를 WAL `fsync` 후 `Step`에 투입하고, 디스크 `ENOSPC`/`EIO` 실패 시에는 메모리 변이 0건 상태에서 네트워크 전송 차단·인메모리 `HaltEpoch` 래치 후 종료코드 `1`로 fail-fast 종료합니다.
- **압축 `timeline.Fact` 메모리 레이아웃 (`<= 144 B`) & `aux *sparseFact` 전체 12종 실행·제어 페이로드**:
  1. **고정 헤더 + 핫패스 스칼라 슬롯 (136 B)**: `timeline.Timestamps`(32 B) + `InstrumentKey uint32`(4 B) + `Flags uint16`(2 B — 10비트: `FactFlagWarmup`, `FactFlagDecisionBarrier`, `FactFlagFundingSettledOverride`, `FactFlagCorpActionSettled`, `FactFlagBarVerifiedRaw`, `FactFlagBarHalted`, `FactFlagBarDelisted`, `FactFlagBarVITriggered`[VI: 변동성 완화장치], `FactFlagBarSessionNXTPre`, `FactFlagBarSessionNXTAfter`) + `Kind FactKind`(`uint8`, 1 B — `encoding.TextMarshaler`/`TextUnmarshaler` 구현; 25종 정규 소문자 snake_case: §2.2 13종 + 실행·제어 12종 `"order_dispatched"`, `"order_broadcast_accepted"`, `"cancel_broadcast_accepted"`, `"order_ack"`, `"order_reject"`, `"order_fill"`, `"order_cancel"`, `"order_cancel_reject"`, `"order_unknown"`, `"liquidation_or_adl"`, `"external_order_submitted"`, `"risk_control_event"`) + 패딩(1 B) + 공용 슬롯 `[6]fixed.Int128`(96 B — `Bar` 6슬롯, `MarkIndex` 3슬롯 `Mark`/`Index`/`UnderlyingRefClose`, `FXRate` 슬롯 0 `Rate`, `FundingRate` 슬롯 0 `Rate`·슬롯 1 `SettledCashflow` 오버라이드, `HorizonWatermark` 슬롯 0 raw `int64` `EstimatedClockOffset`).
  2. **희소·대용량 페이로드 비공개 포인터 (`aux *sparseFact`, 8 B → 총 144 B)**: `internal/timeline` 내부에서만 생성·불변 보장되며 읽기 전용 접근자만 노출합니다:
     - *시장 희소 5종*:
       - `Series`(`SeriesMeta() (SeriesPayload, bool)`), `BookL2Snapshot`/`BookL2Delta`(`type BookLevel struct { Price, Qty fixed.Int128 }`, `BidCount()`, `BidAt(i) BookLevel`, `AskCount()`, `AskAt(i) BookLevel`, `BookSequence() uint64`, `CopyLevels(dstBids, dstAsks []BookLevel)`), `CorpAction`(`CorpActionData() (CorpActionPayload, bool)`, `CorpActionOverride() *CorpActionAllocationOverride` — Tier 0 `internal/timeline` 단일 소유: `type CorpActionAllocationOverride struct { ParentNewShares *fixed.Int128; NewShares, CILCash, CILCostBasis, WithholdingTax, GrossCashOverride, ParentCostBasisDelta, CostBasisDelta fixed.Int128 }`)를 제공합니다.
       - `Disclosure`: `DisclosureMeta() (timeline.DisclosureMeta, bool)`(Tier 0 `{RceptNo, Supersedes string; SubKind uint16}`)와 `DisclosureJSON() ([]byte, bool)`을 제공합니다. `internal/event/event.go`는 `type DisclosureDetail interface { DisclosureFamily() Family }`를 정의하며 `ParsedDisclosure.AvailableTs`와 `opendart.RawDisclosure.{AvailableTs,EventTs}`를 `int64`(UTC 마이크로초)로 전환합니다. 7개 공시 파서(`buyback`·`contract`·`governance`·`mezzanine`·`ownership`·`rights`·`tender`)는 모두 `Parse()`에서 `AvailableTs = 0`을 반환하고, `codec.ToDisclosureFact`가 `d.AvailableTs == 0`일 때 `cal.SessionCloseMicros(d.EventDate)`로 단일 채움합니다. `quarantine.go`의 `QuarantinedDisclosure`는 `DisclosureFamily() Family`를 구현하고 `UnreadFields []string`(정렬·중복 제거된 쉼표 분할 문자열, `forward.QuarantinedDisclosureMeta.UnreadFields`와 1:1 일치)과 **`(d ParsedDisclosure) StreamPayload() DisclosureDetail`**(리시버 `ParsedDisclosure`, 기존 `any`에서 좁힘)을 제공합니다(`QuarantinedIn(*timeline.Stream)`은 `ManifestMeta.QuarantinedDisclosures`로 대체 삭제).
       - *공시 코덱 fan-in 하위 패키지 (`internal/event/codec`)*: Go 순환 의존 및 `clock_wall` 가변 전역 금지를 준수하기 위해 `internal/event` 모듈 내 단방향 fan-in 패키지 `internal/event/codec`이 `ToDisclosureFact(d event.ParsedDisclosure, key uint32, cal spec.Calendar, seq uint64) (timeline.Fact, error)`(`event.go`에서 이관), `ParseDisclosure(in event.DisclosureInput) (event.ParsedDisclosure, error)`(7개 파서 디스패치 + `rejectMalformedTender` 이관), `ValidateSupersedesChain(docs []event.ParsedDisclosure) error`, `DecodeDisclosure(meta timeline.DisclosureMeta, rawJSON []byte) (event.DisclosureDetail, error)`, `EncodeDisclosure(detail event.DisclosureDetail) (subKind uint16, rawJSON []byte, err error)`(예약 `sub_kind == 8 [Admin]`은 `ErrUnsupportedDisclosureFamily` 반환), `DisclosureFamily(reportName string) (event.Family, bool)`을 제공합니다.
     - *정산 플래그 시장 팩트의 선택적 `ControlMeta`*: `FactFlagFundingSettledOverride`가 설정된 `FactFundingRate`와 `FactFlagCorpActionSettled`가 설정된 `FactCorpAction`에 한해 `aux *sparseFact`에 선택적 `ControlMeta`(`VenueEventID`, `RealmKey`, `SleeveID`)를 부착할 수 있습니다(백테스트 일반 스칼라 `FundingRate`는 `aux == nil` 0-할당 유지). Phase 1 `internal/runtime.Step`은 `RiskControlEvent`뿐 아니라 모든 정산 플래그 팩트에서도 `VenueEventID != ""`이면 `AppliedLedgerEventIDs`로 멱등 중복 차단합니다.
     - *실행·대역외 제어 12종*(Tier 0→Tier 1/`spec` 순환 의존 차단을 위해 `internal/timeline`은 표준 타입·`fixed.Int128`만 사용하는 Tier 0 `ControlMeta` + `ControlJSON() ([]byte, bool)`을 노출하고, Tier 1 `internal/runtime`이 이를 `spec.CorrelationEnvelope` 및 타입별 페이로드로 디코딩):
       - `timeline.ControlMeta`: `{ControlSource uint8; OrderAction uint8 [0=Unspecified, OrderActionSubmit=1, OrderActionCancel=2]; CancelStage uint8 [CancelStageLatched=1, CancelStageDispatched=2]; CancelSticky bool; HaltReasonMask uint16; HasPostFillIsolatedLocked bool; PostFillIsolatedLocked fixed.Int128; WindowElapsed bool; ReasonCode, RealmKey, SleeveID, IntentID, ClientOrderID, VenueOrderID, VenueFillID, VenueEventID, FeeAsset, LocateID string; DecisionTimeUs, SubmittedAtUs int64; Nonce, ExpiresAfterMs uint64; Side uint8 [0=Unspecified, 1=Buy, 2=Sell]; OrderType uint8 [0=Unspecified, 1=Market, 2=Limit, 3=StopLimit]; TIF uint8 [0=Unspecified, 1=GTC, 2=IOC, 3=FOK, 4=PostOnly, 5=Day, 6=MOO, 7=MOC]; ReduceOnly bool; Qty, CumFilledQty, Price, LimitPrice, StopPrice, Fee, Tax, InsuranceCredit fixed.Int128; RawJSON []byte}`. 닫힌 **`timeline.ControlSource` (`uint8`)** 상수 표는 `ControlSourceReconcile=1, ControlSourceOperator=2, ControlSourceWarmup=3, ControlSourceSleeveGuard=4, ControlSourceKillSwitch=5, ControlSourceCoordinator=6, ControlSourceBackpressure=7, ControlSourceEmergencyFlatten=8`로 고정하며, `FactOrderDispatched`는 `meta.LocateID`를 `WorkingOrderView.LocateID`에 저장해 `FactOrderFill -> FillPosting.LocateID`로 전달합니다.
       - `OrderFill`: `VenueFillID != ""`이면 `AppliedFillIDs[ClientOrderID].FillIDs` 존재 시 멱등 스킵합니다. 체결 ID 미제공 폴백(`VenueFillID == ""`)에서는 (a) `ControlSource == ControlSourceReconcile` 시 `ReconciledCumFilledQty = max(ReconciledCumFilledQty, wo.FilledQty + meta.Qty)`로 갱신하고, (b) 비-대사 실시간 WS 체결 시 `meta.CumFilledQty > 0 && meta.CumFilledQty <= wo.ReconciledCumFilledQty`(또는 이미 `StateFilled`)이면 멱등 스킵하며, `meta.CumFilledQty == 0 && wo.ReconciledCumFilledQty > 0`이면 중복 위험으로 대사/`HaltManual`을 트리거합니다. `HasPostFillIsolatedLocked == true`이면 `FillPosting.PostFillIsolatedLocked = &meta.PostFillIsolatedLocked`로 전달합니다.
       - `RiskControlEvent` 닫힌 `ReasonCode` 전이 표 (20종; `VenueEventID != ""`이고 `AppliedLedgerEventIDs`에 존재하면 멱등 스킵; 미등록 `ReasonCode`는 `ErrUnknownRiskControlReason`으로 에러 반환):

         | `ReasonCode` | 분류 / Payload | 적용 효과 |
         | :--- | :--- | :--- |
         | `"bootstrap"` | 원장 / `ledger.BootstrapRequest` | `GLControl.ApplyBootstrap`으로 신규 `Realm` 개시잔고 적재 |
         | `"reconcile_mark_snapshot"` | 스냅샷 / `ReconcileMarksPayload` | 비공개 `setMarkAndFX` 전용 적용(호라이즌 전진·전략 콜백 없음) |
         | `"external_cashflow"` | 원장 / `CashFlowEventPayload` | `GLControl.ApplyExternalCashFlow` + `FXRate(Asset -> AccountBaseCurrency)` 환산 후 `NetExternalCashFlowToday` 갱신 |
         | `"baseline_cashflow_adjust"` | 스냅샷 / `BaselineCashFlowAdjustPayload` | `GLControl` 무변경, `FXRate(Asset -> AccountBaseCurrency)` 환산 `Delta`만 `DailyBaselines[realm].NetExternalCashFlowToday`에 가감 + `RollingHash` 반영(KIS 멀티슬리브 `SleeveTransferClearing` 내부 이전 보정용) |
         | `"daily_rollover"` | 스냅샷 / `DailyRolloverPayload` | `DailyBaselines[realm]` 갱신, `DailyLossBreached = false`, `HaltReasons[realm] &^= HaltDailyLoss` 및 `HaltedRealms` 재계산 |
         | `"interest_settled"` | 원장 / `InterestOverridePayload` | `GLControl.ApplyInterest` 적용 |
         | `"borrow_fee_settled"` | 원장 / `BorrowFeeOverridePayload` | `GLControl.ApplyBorrowFee` 적용 |
         | `"settlement_matured"` | 원장 / `SettlementMaturedPayload` | `GLControl.ApplySettlement`(`Asset`·`SettledOverride` 적용; 부트스트랩 `UnsettledCash` 정산 및 매칭 `PendingSettlement` FIFO 차감) |
         | `"isolated_collateral_adjusted"` | 원장 / `IsolatedCollateralPayload` | `GLControl.ApplyIsolatedCollateral` 적용 |
         | `"insurance_clearance"` | 원장 / `InsuranceClearancePayload` | `GLControl.ApplyInsuranceClearance` + `HaltLiquidation` 래치(온라인 `MarginCross` 보험기금 보전) |
         | `"compaction_prune"` | 스냅샷 / `CompactionPrunePayload` | 비공개 `pruneHistory` 실행 + `LedgerPruneWatermarkUs[r] = max(prev, payload[r])` 단조 갱신(`OpenForensic` 0-ULP·`RollingHash` 동기화) |
         | `"halt_triggered"` | 위험제어 / `{}` | `mask = ControlMeta.HaltReasonMask != 0 ? mask : HaltManual`, `HaltReasons[realm] \|= mask`, `HaltedRealms = true`, `HaltEpoch++` |
         | `"daily_loss_breached"` | 위험제어 / `{}` | `DailyLossBreached = true`, `HaltReasons[realm] \|= HaltDailyLoss`, `HaltedRealms = true`, `HaltEpoch++` |
         | `"venue_protocol_anomaly"` | 위험제어 / `{}` | 불법 WAL 레코드(poison pill) 사전 격리 기록, `HaltReasons[realm] \|= HaltManual`, `HaltedRealms = true`, `HaltEpoch++` |
         | `"halt_cleared"` | 위험제어 / `{}` | `ControlSourceReconcile`: `HaltReconcileUnknown`만 해제(영구 래치 보존); `ControlSourceOperator`: `HaltReasons = 0`·`DailyLossBreached = false` 리셋 후 `HaltedRealms` 재계산 |
         | `"sleeve_guard_reject"`, `"outbound_queue_full"`, `"warmup_start"`, `"warmup_end"`, `"schedule_cancel_dispatched"` | 감사·논스 no-op 5종 / `{}` | 원장·`HaltedRealms` 무변경, 텔레메트리·`RollingHash` 기록 전용(`schedule_cancel_dispatched`는 `ControlMeta.Nonce` 영속화) |

       - *`internal/timeline` 팩트 생성자 & `internal/runtime` `RiskControlEvent` 페이로드 Go 타입 (Phase 1 동결)*: `internal/timeline`은 비공개 `aux *sparseFact`를 캡슐화하는 생성자·보조 메서드(전부 `<= 4` 인자 준수)를 제공합니다:

         ```go
         // package timeline
         func NewBarFact(ts Timestamps, key uint32, p BarPayload) Fact
         func NewTradeTickFact(ts Timestamps, key uint32, p TradeTickPayload) Fact       // {Price, Qty fixed.Int128; AggressorSide uint8; Sequence uint64}
         func NewQuoteL1Fact(ts Timestamps, key uint32, p QuoteL1Payload) Fact           // {BidPrice, BidQty, AskPrice, AskQty fixed.Int128}
         func NewFundingRateFact(ts Timestamps, key uint32, rate, override fixed.Int128) Fact
         func NewSettledFundingRateFact(ts Timestamps, key uint32, settled fixed.Int128, meta ControlMeta) Fact // FactFlagFundingSettledOverride + ControlMeta
         func NewMarkIndexFact(ts Timestamps, key uint32, p MarkIndexPayload) Fact       // {Mark, Index, UnderlyingRefClose fixed.Int128}
         func NewFXRateFact(ts Timestamps, key uint32, rate fixed.Int128) Fact
         func NewUniverseStatusFact(ts Timestamps, key uint32, status uint8) Fact
         func NewSeriesFact(ts Timestamps, key uint32, p SeriesPayload) Fact
         func NewBookL2SnapshotFact(ts Timestamps, key uint32, seq uint64, p BookL2Payload) Fact // {Bids, Asks []BookLevel}
         func NewBookL2DeltaFact(ts Timestamps, key uint32, seq uint64, p BookL2Payload) Fact
         func NewDisclosureFact(ts Timestamps, key uint32, meta DisclosureMeta, rawJSON []byte) Fact
         func NewCorpActionFact(ts Timestamps, key uint32, p CorpActionPayload) Fact     // p.Override 포함
         func NewSettledCorpActionFact(ts Timestamps, key uint32, p CorpActionPayload, meta ControlMeta) Fact // FactFlagCorpActionSettled + p.Override + ControlMeta
         func NewHorizonWatermarkFact(ts Timestamps, clockOffsetUs int64, barrier bool) Fact
         func NewControlFact(ts Timestamps, kind FactKind, key uint32, meta ControlMeta) Fact // meta.RawJSON 내장
         func (f Fact) WithWarmup() Fact
         func (f Fact) ControlMeta() (ControlMeta, bool)
         ```

         `RiskControlEvent` JSON 페이로드 구조체는 `internal/runtime`이 단일 소유합니다:

         ```go
         type ReconcileMarksPayload struct {
             Marks map[spec.InstrumentID]MarkSnapshot `json:"marks"`
             FX    map[string]FXSnapshot              `json:"fx"`
         }
         type CashFlowEventPayload struct { SleeveID string `json:"sleeve_id"`; Asset spec.AssetID `json:"asset"`; Delta fixed.Int128 `json:"delta"` }
         type BaselineCashFlowAdjustPayload struct { Asset spec.AssetID `json:"asset"`; Delta fixed.Int128 `json:"delta"` }
         type DailyRolloverPayload struct { RolloverDate string `json:"rollover_date"`; RolloverTsUtcUs int64 `json:"rollover_ts_utc_us"`; EquityRollover fixed.Int128 `json:"equity_rollover"` }
         type InterestOverridePayload struct { SleeveID string `json:"sleeve_id"`; Asset spec.AssetID `json:"asset"`; Amount fixed.Int128 `json:"amount"` }
         type BorrowFeeOverridePayload struct { SleeveID string `json:"sleeve_id"`; InstrumentID spec.InstrumentID `json:"instrument_id"`; Amount fixed.Int128 `json:"amount"` }
         type SettlementMaturedPayload struct { SleeveID string `json:"sleeve_id"`; Asset spec.AssetID `json:"asset"`; Amount fixed.Int128 `json:"amount"` }
         type IsolatedCollateralPayload struct { SleeveID string `json:"sleeve_id"`; InstrumentID spec.InstrumentID `json:"instrument_id"`; Delta fixed.Int128 `json:"delta"` }
         type InsuranceClearancePayload struct { SleeveID string `json:"sleeve_id"`; Asset spec.AssetID `json:"asset"`; Amount fixed.Int128 `json:"amount"` }
         type CompactionPrunePayload struct { LedgerPruneWatermarkUs map[spec.Realm]int64 `json:"ledger_prune_watermark_us"` } // 각 Realm별 last_reconciled_ledger_us[r] - 14d
         ```

#### 5.2 `SimulatedBacktest` vs `ForensicReplay` 모드, 의사결정 배리어 & `VenueMechanics` 체결·수수료 결정표

- **의사결정 배리어(Decision Barrier) 통일 규약 & `RollingHash` 갱신 입도**: `Strategy.OnFact`는 단일 팩트를 받아 내부 상태·시그널만 갱신하고 `Intent`를 방출하지 않으며, 주문 판단은 `Strategy.OnDecision(availUs, view)`에서만 수행합니다.
  - **`SimulatedBacktest` 모드 (`runtime.Run` 시가/종가 분리 5단계 루프 — `VenueMechanics` 외부 구동)**: `VenueMechanics`는 순수 `Step` 내부가 아니라 `runtime.Run` 드라이버 루프가 구동합니다. 동일 `SourceAvailable = T`의 시장 팩트 묶음에 대해 `runtime.Run`은 시가 전(Step 1)·시가/장중 체결(Step 2a)·종가 정산/펀딩/청산(Step 2b)·전략 갱신(Step 3)·배리어(Step 4)·접수(Step 5) 순서로 실행합니다:
    1. **Step 1 (시가 전)**:
       - *일 경계 선행 정산*: **`ApplyInterest`·`ApplyBorrowFee`를 먼저 실행**(`D-1` 종가 잔고 및 `st.lastMarks` 사용 — 시가 `MOO` 체결에 의한 전일 이자/대차비 왜곡 및 신규 공매도 소급 과금 차단)합니다.
       - *시가 전 팩트 & 권리락 역스케일*: `UniverseStatus(0)`, `CorpAction(1)`, `FXRate(2)`를 정렬 순으로 **`Step(st, f)`에 투입**(원장·마크 반영 및 `Strategy.OnFact` 호출)하고 만기 `ApplySettlement`(`MaturityAvailUs <= T`)을 적용합니다. `102`–`106`·`109` 권리락 시 대기 `WorkingOrders`를 `CancelReasonCorpAction`으로 즉시 취소하며, `102`–`104`·`106`(`Num > 0 && Den > 0`)은 기존 `TsUtcUs`/`BidTsUtcUs`/`AskTsUtcUs`를 변경하지 않은 채 `st.lastMarks[id]`의 `Price`·`BidPrice`·`AskPrice`를 `MulDivFloor(px, Den, Num)`으로 역스케일링하고 `105 Spinoff`는 모회사 마크를 `MulDivFloor(px, Den - Num, Den)`으로 조정·미존재 자회사 초기 마크를 `MulDivFloor(px, Num, Den)`(동일 `TsUtcUs` 승계)으로 시드합니다.
    2. **Step 2a (시가·장중 체결) & Step 2b (종가 정산·펀딩·만기·강제청산)**:
       - *2a*: 비-`MOC` 기존 `WorkingOrders`(`FillDelayBars` 충족분)를 `T`의 `Bar(5)`(`Open`/장중 `Low`/`High`)/`QuoteL1(6)`/`BookL2` 기준으로 체결·만료 평가하고 `FactOrderFill`/`FactOrderCancel`을 `Step`에 투입합니다. `MarginCashOnly` 현물 계좌의 `OrderMarket`(`MOO`/`IOC`/`Day`) 매수 주문이 익일 시가 갭 상승으로 체결 시점에 `SettledCash`가 부족하면 가용 현금 이내 최대 `LotStep` 배수만 부분 체결하고 잔량은 `CancelReasonInsufficientCash`로 취소합니다(`TIFFOK`는 전량 취소; 음수 `SettledCash` 금지).
       - *2b*: 먼저 `T`의 `Bar(5)`/`QuoteL1(6)`/`TradeTick(7)`/`BookL2` 종가·방향별 호가 마크(KRX 바 위생·단측 호가 경계 규칙 적용)를 내부 `setMarkAndFX`로 `st.lastMarks`에 선행 반영(`Strategy.OnFact` 미호출)해 현물·공매도 담보 마크를 `T` 시점으로 정렬합니다. 이어 `MarkIndex(3)`, `FundingRate(4)`를 정렬 순으로 **`Step(st, f)`에 투입**(원장·마크 반영 및 `Strategy.OnFact` 호출)한 뒤, 2a 체결 이후에도 만기에 도달해 잔존한 공매도 로트에 한해 시스템 생성 `TIFMOC` 자동 상환 주문(`FillDelayBars = 1` 예외)을 방출해 `Bar(T).Close`에서 즉시 체결(기존 전략 `TIFMOC` 주문 포함)합니다. 이어 `MarginEngine` 강제청산을 평가하며, `ApplyLiquidation`으로 `HaltLiquidation`이 발동하면 즉시 해당 `Realm`의 모든 활성 `WorkingOrders`를 `FactOrderCancel(CancelReasonLiquidation)`으로 취소합니다(온라인 `reducer_live.go` 동일).
    3. **Step 3 (나머지 시장 팩트 전달)**: `T`의 나머지 `Bar(5)`..`Disclosure(11)` 시장 팩트를 정렬 순으로 `Step(st, f)`에 투입해 `Strategy.OnFact`를 갱신합니다(Step 1 `0..2` → Step 2b `3..4` → Step 3 `5..11` 순으로 `0..11` 전 팩트가 중복 없이 1회씩 전달됨).
    4. **Step 4 (의사결정 배리어 & `PositionRiskRules`)**: `T` 말미에 합성 `timeline.FactHorizonWatermark(FactFlagDecisionBarrier)`를 `Step`에 투입해 `Online`/`ForensicReplay`와 동일한 배리어 경로로 `Strategy.OnDecision(T, view)`를 1회 호출합니다. `RunConfig.PositionRiskRules`가 등록되어 있으면(예: Phase 3a `internal/tokenizedspec`), 동일 배리어에서 `PositionRiskRules`가 전략 의도보다 우선권을 갖습니다:
       - *사전 차단 & 취소*: 허용 상한 `MaxPositionAbsQty`를 초과하는 전략의 신규 진입 `Intent`는 거부하고, 증가 방향의 기존 미체결 `WorkingOrders`와 즉시 체결이 보장되지 않는 청산 방향 지정가(`GTC`/`Day`/`PostOnly`) 대기 주문에 선행 `IntentCancel`을 방출합니다.
       - *자동 축소 산출*: `workingReduceOnlyQty`는 진행 중인 `TIFIOC`/`OrderMarket` 축소 주문만 산입해 `requiredTrimQty = max(0, |pos| - maxAbsQty - workingReduceOnlyQty) > 0`이면 같은 방향 전략 `ReduceOnly` 주문이 없을 때는 `requiredTrimQty` 주문을 새로 방출하고, 그보다 작은 같은 방향 `ReduceOnly` 주문이 있을 때는 합산(append)하지 않고 `requiredTrimQty`로 대체(override)합니다(`PositionRiskRule` 자동 축소 주문은 취소 대기 중인 동일 방향 주문과의 중복 차단 규칙 예외).
       - *`Online` 모드 직렬화·재평가 & 비-네이티브 시장가 변환*: `Online` 모드 `reducer_live.go`에서는 동일 종목의 `IntentCancel`과 `ReduceOnly` 축소 주문이 함께 방출된 경우 거래소 `ReduceOnly` 거부를 막기 위해 축소 주문을 취소 뒤로 직렬화합니다. 차단 대상 주문이 **`StateCanceled`, `StateFilled`, `StateRejected` 어느 종결 상태로 전이하든** 모든 차단 주문이 종결된 직후(및 크래시 복구 Step 2 대사 완료 직후) `PositionRiskRules`를 결정론적으로 재평가해 `|pos| > maxAbsQty` 잔여 초과분을 대역외 **`FactExternalOrderSubmitted(ReduceOnly=true)`**(`ExternalOrderSeq`)로 발송·기록합니다(`OrderCancelReject` 후 주문이 여전히 활성이면 유계 재시도, 타임아웃·한도 초과 시 `HaltManual` + `AlertSink` 경보). 자동 축소 `Intent`는 `OrderType = OrderMarket, TIF = TIFIOC`로 방출하며, Hyperliquid L1처럼 네이티브 `OrderMarket`이 없는 거래소 어댑터는 `SubmitOrderReq.MarkPrice`와 `MaxSlippageBps`로 `MarkPrice × (1 ± MaxSlippageBps/10000)`(`TickTable` 및 Hyperliquid 최대 유효숫자 5자리·`6 - szDecimals` 소수 제한 방향별 양자화) 공격적 `OrderLimit + TIFIOC`로 결정론적 변환합니다.
    5. **Step 5 (주문 접수·즉시 취소)**: 반환된 `BoundIntent`를 `VenueMechanics`에 접수해 `timeline.FactOrderDispatched` 및 즉시 검증 결과(`timeline.FactOrderAck`/`timeline.FactOrderReject`)를 `Step`에 투입합니다(`Action == IntentCancel`은 `FillDelayBars` 지연 없이 동일 타임스탬프 `T`의 5단계에서 즉시 `timeline.FactOrderCancel`로 종결해 `T+1` 체결을 차단합니다).

    `tender`/`rights` 공시 전략은 공시 `SourceAvailable` 수신 직후 다음 체결 가능 바/호가에서 진입하는 단일 규칙으로 통일하며, 시뮬레이션 강제청산은 대상 포지션을 **정규 `InstrumentID` 문자열 오름차순**으로 정렬해 `MarkPrice ± SlippageBps` + `TakerFeeBps`로 청산하고 해당 `Realm`을 `Halt`로 전환합니다. `RunResult.EquityCurve` 버킷 샘플링은 `DefaultRealm` 거래소의 `ExecutionCalendar`를 기준으로 `EvalReturnInterval == "1d"` 시 `cal.TradingDateAt(availUs)` 키, `"1h"`(`cal.Is24x7() == true` 전용) 시 UTC 정시 버킷 `availUs / 3_600_000_000` 키의 마지막 시점 값으로 덮어씁니다.
  - **`Online` (`EnvPaper`/`EnvLive`) & `ForensicReplay` 모드**: 온라인 실행 중 `reducer_live.go`가 바/폴링 의사결정 경계마다 `FactFlagDecisionBarrier` 비트가 설정된 `timeline.FactHorizonWatermark` 팩트를 통합 WAL에 기록해 `Step`에 투입합니다(KRX 일봉 전략의 `18:00 KST` EOD 의사결정이 생성한 `TIFMOO` 주문은 NXT 애프터마켓[`15:40–20:00 KST`]으로 오라우팅하지 않고 익일 KRX 장전 동시호가[`08:30–09:00 KST`] 제출 창에 발송해 `FillDelayBars = 1` 시가 체결 백테스트와 정렬). `ForensicReplay`는 `internal/execution.OpenForensic` 스트림을 `VenueMechanics` 없이 그대로 `Step`에 재주입하므로 동일한 배리어 시점에 동일한 `OnDecision`이 호출되고, `FactFlagWarmup` 팩트는 `OnWarmupFact`만 호출해 동일 바이너리·아키텍처 기준 0-ULP 동치성을 보장합니다.
  - **`NewRuntimeState` 초기화 & `cfg.Mode`별 비-주문 원장 전표 분기 규약 (Phase 1 동결 — [D9](#resolved-design-decisions))**:
    - `NewRuntimeState`는 `cfg.AssetSpecProvider != nil`이면 `ValidateRunConfig(cfg.BarInterval, cfg.FillDelayBars)`를 선행 검증(및 미지정 규칙 병합)하고, `DefaultRealm ∪ values(InstrumentRealms) ∪ keys(InitialCapital)` 전 `Realm`에 빈 `GLControl`(거래소별 `MarginRules[realm.VenueID]` 우선·부재 시 `internal/ledger` 기본 마진 규칙 적용)을 생성합니다. `cfg.Mode == RunModeSimulatedBacktest`에서는 각 `GLControl`에 **`gl.SetMinStalenessDuration(2 * parseBarInterval(cfg.BarInterval))`**(온라인·포렌식 `0`)을 설정하고 `cfg.InitialCapital` 자동 `ApplyBootstrap`을 수행하며, `RunModeOnline`/`RunModeForensicReplay`에서는 `Restore` 또는 WAL `"bootstrap"` `"LEDGER_EVENT"`로만 잔고를 적재해 이중 부트스트랩을 차단합니다.
    - `cfg.Mode == RunModeSimulatedBacktest`: `internal/runtime/runner.go` 드라이버 루프가 위 Step 1(`ApplyInterest`/`ApplyBorrowFee`/`ApplySettlement`) 및 Step 2b(종가 마크 정렬·`DailyRollover`·만기 `TIFMOC`·`MarginEngine` 강제청산)에서 `RuntimeState` 비공개 페이즈 메서드를 호출하며, `Step(st, f)`는 유입된 `FactFundingRate`/`FactCorpAction` 원장 전기 및 `ApplyFill` 직후 `MarginIsolated` 연쇄 강제청산을 수행합니다.
    - `cfg.Mode ∈ {RunModeOnline, RunModeForensicReplay}`: `Step`은 모든 자동 시간 기반 원장 전기와 미플래그 시장 `FactFundingRate`/`FactCorpAction` 원장 반영을 억제(예측 펀딩 틱은 `Strategy`/`internal/signal`에만 전달)하고, 브로커 대사·GL-First `"LEDGER_EVENT"`로 주입된 명시적 정산 플래그(`FactFlagFundingSettledOverride`, `FactFlagCorpActionSettled`), 명시적 `FactRiskControlEvent` `reason_code`, 또는 거래소 `FactLiquidationOrADL`에 한해 `GLControl`을 갱신합니다. **특히 `FactFlagFundingSettledOverride`/`FactFlagCorpActionSettled` 정산 전용 팩트는 `reconcile_mark_snapshot`과 동일하게 `MarketCausalHorizon`을 전진시키지 않고 `Strategy.OnFact`/`OnWarmupFact` 호출도 억제해 `GLControl` 원장 전기 전용으로만 처리합니다**(Step 2 다운타임 정산이 Step 3 워밍업 바 타임스탬프를 클램프하거나 전략에 이중 전달되는 오류 차단).
  - **`RollingHash` 갱신 입도 및 프리이미지**: 1.58억 팩트 분봉 백테스트의 무동작 배리어(단일 실행 약 158만 회, `Court` 최대 36회 스윕 합산 최대 약 5,676만 회) SHA-256 병목을 방지하기 위해 `StepOutput.RollingHash`는 **실제 출력·상태 변화(`len(Intents) > 0 || len(Journal) > 0 || len(Rejects) > 0 || Halted || ControlMutation`)가 발생한 스텝에서만** 갱신합니다(`TelemetrySink.OnStep`의 `hasStateMutation`은 P1 우선 컷오프가 거부·제어 전용 스텝에 치우치지 않도록 `Rejects`·`ControlMutation`을 제외한 의도적 부분집합 `len(Intents) > 0 || len(Journal) > 0 || Halted` 사용). `PrefixHashCutoffUs` 경계 도달 시에는 추가 해시 갱신을 수행하지 않고 누적된 현재 `st.rollingHash` 값을 `RunResult.PrefixRollingHash`로 그대로 캡처(복사)해 Pass 1·Pass 2의 비-변이 컷오프 일치를 보장합니다. 프리이미지는 `SHA-256(prevHash || bigEndianInt64(availUs) || canonical(Intents) || canonical(Journal) || canonical(Rejects) || haltedByte || canonical(ControlMutation))`로 고정합니다(`ControlMutation == true`일 때 `{ReasonCode, ControlSource, RealmKey, SleeveID, RawJSON}` 정규 바이트 결합, 비제어 스텝은 빈 바이트).
- **`VenueMechanics` 공통 엣지케이스 규약**:
  - `FillDelayBars` 기본값은 `1`로 설정합니다(의사결정 바 `t`에서 생성된 주문은 `t + FillDelayBars` 바부터 체결 적격이며 `OrderLimit`·`OrderStopLimit`에 동일 적용; `0`은 동일 바 시뮬레이션 금지 대신 테스트 전용 명시 설정입니다).
  - `FactFlagBarHalted`·`FactFlagBarVITriggered`·`FactFlagBarDelisted` 또는 `Bar.Volume == 0`인 바에서는 체결을 발생시키지 않습니다. `TIFGTC`는 거래일을 넘어 이월하고, `TIFDay`는 **장중 바**(`availUs < cal.SessionCloseMicros(d)`)에서만 이월하며 **세션 종가**(`availUs >= cal.SessionCloseMicros(d)`, 적격 일봉 `1d` 바 종료 시점 포함; 거래정지·VI·무거래량 바에서도 동일 적용)에는 `OrderMarket`·`OrderLimit` 모두 미체결 잔량을 `StateCanceled(CancelReasonExpired)`로 만료시킵니다(`TIFIOC`/`TIFFOK`/`TIFMOO`/`TIFMOC`는 바 종료 시 즉시 만료).
  - 정수주 종목(`AllowFractionalQty == false`)에서 `floor(bar.Volume × MaxParticipationBps / 10000) == 0`이면 해당 바 체결 가능 수량은 `0`주(`1`주 올림 금지)이며 `TIFGTC`·장중 `TIFDay`는 다음 바 이월, 세션 종가 `TIFDay` 및 `IOC`/`FOK`/`MOO`/`MOC`는 취소합니다.
  - *시뮬레이션 `FeeAsset` 결정 규칙*: `SimulatedBacktest` `VenueMechanics`는 `FillPosting.FeeAsset`을 `VenueSpec.DefaultFeeAsset != ""`이면 해당 자산, 비어 있으면 `perp`는 `ListingSpec.MarginAsset`·비-`perp`는 `ListingSpec.QuoteAsset`으로 결정론적 설정합니다(`FeeAsset == Base` 및 제3통화 `BNB` 수수료 경로는 온라인/포렌식 실체결 및 `internal/ledger` 단위 테스트 전용).
- **`VenueMechanics` 체결·수수료 결정표**:

  | `OrderType` / `TIF` | `Bar` (OHLC) 체결·트리거 규칙 | `QuoteL1` / `BookL2` 체결 규칙 | 수수료 티어 |
  | :--- | :--- | :--- | :--- |
  | `OrderMarket` (`IOC` / `FOK` / `Day` / `MOO` / `MOC`) | 다음 체결 가능 바 `Open`(`MOC`는 `Close`) + 방향별 `SlippageBps`(+NXT 세션 시 `NXTSlippageExtraBps`), `MaxParticipationBps` 상한 적용: 초과 잔량은 `TIFFOK` 전량 취소, `TIFIOC`/`MOO`/`MOC` 상한 체결 후 잔량 즉시 취소(`CancelReasonExpired`), `TIFGTC` 다음 바 이월, `TIFDay` 장중 바(`availUs < SessionCloseMicros(d)`)만 이월·세션 종가(일봉 포함) 미체결분 즉시 `StateCanceled(CancelReasonExpired)` | 반대 최우선/L2 호가 잔량 순차 소진(`FOK` 전량 불가 시 전량 취소) | `TakerFeeBps` |
  | `OrderLimit` (`GTC` / `Day` / `IOC` / `FOK`) | 매수 `Low <= LimitPrice`(매도 `High >= LimitPrice`) 시 `min(Open, LimitPrice)`(매도 `max(Open, LimitPrice)`) 체결; `IOC`/`FOK` 미체결 잔량 즉시 취소, `TIFDay` 장중 바만 이월·세션 종가(일봉 포함) 미체결분 `StateCanceled(CancelReasonExpired)` | 즉시 교차 수량은 호가 가격 체결(`Taker`), 잔여 `GTC`/`Day`는 지정가 대기 후 가격 관통 시 `LimitPrice` 체결(`Maker`) | 교차 즉시 체결 `TakerFeeBps`, 오더북 대기 체결 `MakerFeeBps` |
  | `OrderLimit` + `TIFPostOnly` | 다음 바 `Open`이 지정가를 즉시 교차(매수 `Open <= LimitPrice`, 매도 `Open >= LimitPrice`)하면 `FactOrderCancel(CancelReasonPostOnlyCross)`(`StateCanceled`), 그 외 관통 시 `LimitPrice` 체결 | 제출 시점(`StateDispatching`, `OrderAck` 이전) 반대 최우선 호가 교차 시 `OrderReject(reason_code="post_only_cross")`, 통과 시 대기 체결 | `MakerFeeBps` |
  | `OrderStopLimit` | 바 `t`에서 `StopPrice` 도달 시 트리거, OHLC 바 내부 경로 모호성 방지를 위해 바 `t+1`부터 `OrderLimit` 규칙 적용 | 호가/체결 틱에서 `StopPrice` 도달 즉시 `OrderLimit` 활성화 | 활성 후 `OrderLimit` 규칙 동일 |

#### 5.3 듀얼 실행 프로토콜 클래스, 정본 전이 매트릭스 & 시계 분리

- **듀얼 실행 프로토콜 클래스 & Tier 1 단일 소유 FSM (`internal/runtime/{fsm.go,testdata/transitions_*.json}`)**:
  1. **`OrderBookProtocol` (KRX/KIS, Binance Spot/Perp)**: **10개 상태**(`StateNone`, `StateDispatching`, `StateAcked`, `StatePartialFill`, `StateFilled`, `StateCancelPending`, `StateCanceled`, `StateRejected`, `StateUnknownSubmit`, `StateUnknownCancel` — `legacy (v1)` `Expired`는 사유 `CancelReasonExpired`를 동반한 `StateCanceled`로 통합) × **17개 이벤트**(`OrderDispatched`, `ExternalOrderSubmitted`, `OrderAck`, `OrderReject`, `PartialFill`, `FullFill`, `CancelRequested`, `CancelDispatched`, `CancelConfirmed`, `OrderCancelReject`, `SubmitTimeout`, `CancelTimeout`, `QueryWorking`, `QueryFilled`, `QueryCanceled`, `QueryRejected`, `QueryNotFound`)의 **170-셀**(`internal/runtime/testdata/transitions_orderbook.json` 정본 명세)을 Phase 1 Tier 1 `internal/runtime.ApplyTransition`에 단일 구현합니다. Tier 3 `internal/execution`(Phase 2a/3b)은 이를 하향 호출하므로 Tier DAG 및 [D9](#resolved-design-decisions) 동결을 위반하지 않고 실시간 실행과 WAL 리플레이가 동일 코드를 실행합니다.
  2. **`OnChainCLOBProtocol` (Hyperliquid L1 — Phase 3b 어댑터 사용, 순수 FSM은 Phase 1 Tier 1 사전 동결)**: 12개 상태(`StateNone`, `StateSigned`, `StateCancelSigned`, `StateSubmitted`, `StateAcked`, `StatePartialFill`, `StateFilled`, `StateCancelPending`, `StateCanceled`, `StateRejected`, `StateUnknownSubmit`, `StateUnknownCancel`) × **19개 이벤트**(위 17개 + `OrderBroadcastAccepted`, `CancelBroadcastAccepted`; `internal/runtime/testdata/transitions_onchain_clob.json`, **228-셀**)로 정의합니다. `SignedOrderPort.PrepareAndSignOrder`/`Cancel` 및 `last_nonce_by_venue["HYPERLIQUID"]` 기록 시점에 단일 `PRE_SUBMIT`(`StateSigned`/`StateCancelSigned`) `Flush + fsync` 후 `BroadcastSigned`를 호출하고, 브로드캐스트 수락 시 `OrderBroadcastAccepted`/`CancelBroadcastAccepted` WAL 팩트로 `StateSubmitted`/`StateCancelPending`으로 전이합니다. 크래시 복구 Step 2에서 `StateSigned`·`StateSubmitted`는 `StateUnknownSubmit`으로, `StateCancelSigned`·`StateCancelPending`은 `StateUnknownCancel`로 승격합니다.
  3. **`MarketType`별 `ReduceOnly` 집행 규약**: `perp` 계약은 거래소 네이티브 와이어 파라미터 `reduceOnly=true`를 전송합니다. 와이어 `reduceOnly` 파라미터를 지원하지 않는 현물(`spot`·`equity`·`etf`, Binance Spot·KIS 현물)에서는 와이어 플래그를 생략하고 `internal/execution` 및 어댑터가 `Side == spec.SideSell` 전용·`Qty <= 확정 보유 롱 수량`·신용/마진 차입 금지(KRX 현금주문 코드 고정) 불변식으로 로컬 강제합니다.

  *(아래 표의 이벤트명은 Go 상수 `FSMEv<Name>`과 1:1 대응합니다. `StateAcked`–`StateRejected` 행의 `OrderBroadcastAccepted`/`CancelBroadcastAccepted`→`noop`은 `OnChainCLOBProtocol`[228-셀] 전용이며 `OrderBookProtocol`[170-셀]에서는 `ErrIllegalTransition`입니다. `SubmitTimeout`/`CancelTimeout`은 비동기 WS 선행 도달 후 HTTP 타임아웃 지연 회송 레이스를 멱등 흡수하기 위해 이미 진행·종결된 상태에서 `noop` 처리합니다. `OrderCancelReject` 수신 시 Tier 1 `Step`은 `wo.CancelRequested = st.IsHalted(realm) || st.dailyBaselines[realm].DailyLossBreached || wo.CancelSticky`로 유지(`CancelSticky = true`는 `ControlSource ∈ {ControlSourceKillSwitch, ControlSourceCoordinator, ControlSourceEmergencyFlatten}` 또는 `PositionRiskRules`가 생성한 `IntentCancel`에 설정되며 `StateCanceled`/`StateFilled` 종결 시에만 해제)하고, Tier 3 `reducer_live.go`는 모든 `wo.CancelRequested == true` 주문(`Halt`·`DailyLossBreached`·`PositionRiskRule`·`CoordDeleveraging`·`CoordNeutralizing`·`emergency-flatten` 포함)에 대해 즉시 `QueryOrder` 상태 확인 후 여전히 활성이면 유계 백오프로 신규 `PRE_SUBMIT(CancelStage=CancelStageDispatched, CancelSticky=wo.CancelSticky)` WAL 레코드를 재발행하고 한도 초과 시 `AlertSink`로 에스컬레이션합니다.)*

  | 현재 상태 | 허용 전이 (미기재 이벤트는 `ErrIllegalTransition` 거부; `noop`은 `changed=false` 멱등 무시; `QueryNotFound` 외 타 응답 수신 시 `NotFoundCount = 0` 리셋) |
  | :--- | :--- |
  | `StateNone` | `OrderDispatched`/`ExternalOrderSubmitted`→`StateDispatching` (`OnChain`: `StateSigned`); `OrderReject`→`StateRejected`(사전 거부) |
  | `StateDispatching` (`OrderBook` 전용) | `CancelRequested`→`StateDispatching`(`changed=true`, `CancelRequested=true` 래치·WAL `"EVENT"` 영속화); `OrderAck`→`StateAcked`; `OrderReject`→`StateRejected`; `PartialFill`→`StatePartialFill`; `FullFill`→`StateFilled`; `CancelConfirmed`→`StateCanceled`(WS `IOC`/`FOK`/`PostOnly` 만료·취소 선행 도착); `SubmitTimeout`→`StateUnknownSubmit`; `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`); `QueryFilled`→`StateFilled`; `QueryCanceled`→`StateCanceled`; `QueryRejected`→`StateRejected` (`CancelRequested==true`이면 `OrderAck`/`PartialFill`/`QueryWorking` 직후 `IntentCancel` 자동 방출) |
  | `StateAcked` | `OrderAck`/`OrderBroadcastAccepted`/`CancelBroadcastAccepted`/`OrderCancelReject`/`SubmitTimeout`/`CancelTimeout`→`noop`; `PartialFill`→`StatePartialFill`; `FullFill`→`StateFilled`; `CancelDispatched`→`StateCancelPending` (`OnChain`: `StateCancelSigned`, `CancelRequested=true` 설정·유지); `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`); `QueryFilled`→`StateFilled` |
  | `StatePartialFill` | `OrderAck`/`OrderBroadcastAccepted`/`CancelBroadcastAccepted`/`OrderCancelReject`/`SubmitTimeout`/`CancelTimeout`→`noop`; `PartialFill`→`StatePartialFill`(`changed=true`, 체결 수량·원장 반영); `FullFill`→`StateFilled`; `CancelDispatched`→`StateCancelPending` (`OnChain`: `StateCancelSigned`, `CancelRequested=true` 설정·유지); `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `QueryWorking`→`StatePartialFill`; `QueryFilled`→`StateFilled` |
  | `StateCancelPending` | `OrderAck`/`OrderBroadcastAccepted`/`CancelRequested`/`CancelBroadcastAccepted`/`SubmitTimeout`→`noop`; `PartialFill`→`StateCancelPending`(`changed=true`, 체결 수량·원장 반영); `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`(`CancelRequested=false`); `OrderCancelReject`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, `CancelRequested=(IsHalted\|\|DailyLossBreached\|\|CancelSticky)` + 경보); `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, `CancelRequested=true` 유지→`IntentCancel` 재방출); `CancelTimeout`→`StateUnknownCancel`(`CancelRequested=true` 유지) |
  | `StateUnknownSubmit` | `CancelRequested`→`StateUnknownSubmit`(`changed=true`, `CancelRequested=true` 래치); `OrderBroadcastAccepted`/`SubmitTimeout`→`noop`(지연 응답 멱등); `OrderAck`→`StateAcked`; `OrderReject`/`QueryRejected`→`StateRejected`; `PartialFill`→`StatePartialFill`; `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`); `QueryNotFound`→`StateRejected`(`Step`이 `NotFoundCount >= 2 && meta.WindowElapsed == true` 둘 다 충족한 경우에만 전이 호출; `CancelRequested==true`이면 `OrderAck`/`PartialFill`/`QueryWorking` 직후 `IntentCancel` 자동 방출) |
  | `StateUnknownCancel` | `OrderAck`/`OrderBroadcastAccepted`/`CancelRequested`/`CancelBroadcastAccepted`/`SubmitTimeout`/`CancelTimeout`→`noop`; `PartialFill`→`StatePartialFill`(`CancelRequested=true` 유지→`IntentCancel` 자동 재방출); `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `OrderCancelReject`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, `CancelRequested=(IsHalted\|\|DailyLossBreached\|\|CancelSticky)` + 경보); `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, **`CancelRequested=true` 유지→`IntentCancel` 자동 재방출**); `QueryNotFound`→**금지**(`ErrIllegalTransition`, 체결/취소 이력 대사 또는 운영자 에스컬레이션) |
  | `StateFilled` | `OrderAck`/`OrderBroadcastAccepted`/`CancelBroadcastAccepted`/`OrderCancelReject`/`CancelConfirmed`/`SubmitTimeout`/`CancelTimeout`/`QueryWorking`/`QueryCanceled`/`QueryFilled`/`PartialFill`(이미 대사된 지연 중복 체결)/`FullFill`(중복)→`noop` (종결 상태·지연 REST 대사 멱등 보호) |
  | `StateCanceled` | `OrderAck`/`OrderBroadcastAccepted`/`CancelBroadcastAccepted`/`CancelConfirmed`/`OrderCancelReject`/`SubmitTimeout`/`CancelTimeout`/`QueryWorking`/`QueryCanceled`→`noop`; `PartialFill` → **`StateCanceled` 유지**(`changed=true`, 취소 후 경합 부분체결 — `RecentlyTerminalOrders`의 `FilledQty`/`CumFillNotional`/`CumFee` 갱신 + 원장 `ApplyFill` 전기 + 텔레메트리 경보, 활성 `WorkingOrders` 복귀 금지로 미종결 잔존 주문·잔고 잠김 차단); `FullFill`/`QueryFilled`→`StateFilled`(잔량 0 도달 시 종결 승격; `RecentlyTerminalOrders`로 컴팩션 경계 보존) |
  | `StateRejected` | `OrderBroadcastAccepted`/`OrderReject`/`OrderCancelReject`/`QueryRejected`/`SubmitTimeout`/`CancelTimeout`→`noop` (종결 상태; `RecentlyTerminalOrders` 보존으로 WS 선행 거부·HTTP 지연 레이스 흡수; 만약 `QueryNotFound` 확정 직후 지연 `FactOrderFill`이 유입되면 WAL 사전 검증이 `venue_protocol_anomaly` + `HaltManual` + `AlertSink`로 격리해 불법 WAL 레코드 루프 차단) |
  | `StateSigned` (`OnChain` 전용) | `CancelRequested`→`StateSigned`(`changed=true`, `CancelRequested=true` 래치·WAL 영속화 — 즉시 `StateCancelPending` 전이 금지); `OrderBroadcastAccepted`→`StateSubmitted`; `OrderAck`→`StateAcked`; `OrderReject`(`halted_before_send` 포함)/`QueryRejected`→`StateRejected`; `PartialFill`→`StatePartialFill`; `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`); `SubmitTimeout`→`StateUnknownSubmit` (`CancelRequested==true`이면 `OrderAck`/`PartialFill`/`QueryWorking` 직후 `IntentCancel` 자동 방출) |
  | `StateSubmitted` (`OnChain` 전용) | `CancelRequested`→`StateSubmitted`(`changed=true`, `CancelRequested=true` 래치·WAL 영속화); `OrderBroadcastAccepted`→`noop`; `OrderAck`→`StateAcked`; `OrderReject`/`QueryRejected`→`StateRejected`; `PartialFill`→`StatePartialFill`; `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`); `SubmitTimeout`→`StateUnknownSubmit` (`CancelRequested==true`이면 `OrderAck`/`PartialFill`/`QueryWorking` 직후 `IntentCancel` 자동 방출) |
  | `StateCancelSigned` (`OnChain` 전용) | `CancelBroadcastAccepted`→`StateCancelPending`; `OrderAck`/`OrderBroadcastAccepted`/`CancelRequested`/`SubmitTimeout`→`noop`; `PartialFill`→`StateCancelSigned`(`changed=true`, 체결 수량·원장 반영); `FullFill`/`QueryFilled`→`StateFilled`; `CancelConfirmed`/`QueryCanceled`→`StateCanceled`; `OrderCancelReject`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, `CancelRequested=(IsHalted\|\|DailyLossBreached\|\|CancelSticky)` + 경보); `QueryWorking`→(`filledQty>0`?`StatePartialFill`:`StateAcked`, `CancelRequested=true` 유지→`IntentCancel` 재방출); `CancelTimeout`→`StateUnknownCancel`(`CancelRequested=true` 유지) |

- **실행 `timeline.Fact`(10종) → `OrderFSMEvent`(19종) 결정론적 매핑 규약**(`LiquidationOrADL`·`RiskControlEvent`는 주문 FSM 미경유): `FactOrderDispatched`는 `ControlMeta.OrderAction == OrderActionSubmit`이면 `FSMEvOrderDispatched`, `ControlMeta.OrderAction == OrderActionCancel && CancelStage == CancelStageLatched`이면 `FSMEvCancelRequested`, `ControlMeta.OrderAction == OrderActionCancel && CancelStage == CancelStageDispatched`이면 `FSMEvCancelDispatched`로 매핑합니다. `FactExternalOrderSubmitted`→`FSMEvExternalOrderSubmitted`, `FactOrderBroadcastAccepted`→`FSMEvOrderBroadcastAccepted`, `FactCancelBroadcastAccepted`→`FSMEvCancelBroadcastAccepted`, `FactOrderAck`→`FSMEvOrderAck`(대사 `ControlSource == ControlSourceReconcile` 시 `FSMEvQueryWorking`), `FactOrderReject`→`FSMEvOrderReject`(`ReasonCode == "query_not_found"` 시 `FSMEvQueryNotFound`, 대사 시 `FSMEvQueryRejected`), `FactOrderFill`→`FSMEvPartialFill`/`FSMEvFullFill`(잔량 `0` 기준; 대사 종결 시 `FSMEvQueryFilled`), `FactOrderCancel`→`FSMEvCancelConfirmed`(대사 시 `FSMEvQueryCanceled`), `FactOrderCancelReject`→`FSMEvOrderCancelReject`, `FactOrderUnknown`→`ControlMeta.OrderAction == OrderActionSubmit`이면 `FSMEvSubmitTimeout`, `OrderActionCancel`이면 `FSMEvCancelTimeout`(미지정 `0`은 `ErrIllegalTransition` fail-closed)으로 결정론적 매핑합니다.
- **소스/로컬 시계 분리 및 시장 단조 경계(`MarketCausalHorizon`) 분리 규약**: `timeline.Timestamps`는 `SourceEvent`, `SourceAvailable`(`>= SourceEvent`), `LocalReceived`, 단조 `IngestSeq` 4개 필드(32 B)를 분리 저장하며, `EnvPaper`/`EnvLive` 온라인 실행 중 추정 클럭 오프셋(`EstimatedClockOffset`)과 거래소별 시장 관측 경계(`MarketCausalHorizon`, **시장 팩트와 `HorizonWatermark`에 의해서만 전진하며 실행·제어 이벤트 타임스탬프와 분리**)를 `HorizonWatermark` 팩트로 기록합니다. `Step(st, f)` 내부에서 `SimulatedBacktest`는 `EffectiveAvailUs = f.SourceAvailable`, `Online`/`ForensicReplay`는 `EffectiveAvailUs = max(prevMarketHorizonUs, f.SourceAvailable)`를 산출해 `timeline.SealFact(EffectiveAvailUs, f)`로 봉인한 뒤 `Strategy`에 전달하며, `internal/signal`의 `MaxAge` 신선도 마스크는 `QuantizedValue(availUs, mode)`에 전달된 의사결정 시각 기준 `availUs - lastInstrumentFactAvailUs`로 결정론적 판정합니다.

### 6. `Realm` 물리 격리, `WAL-First`, 크래시 안전 컴팩션, KIS 멀티슬리브 합성, Cross-Realm Coordinator

#### 6.1 `Realm` OS 격리, 멀티-`Realm` 자격증명 해석 & 실행 포트

- **`Realm` OS 격리 & 파일시스템 권한 (`internal/execution/realm.go`)**: Tier 0 `spec.Realm` 값 타입에 대응하는 OS 런타임 래퍼입니다.
  - 디렉터리 경로 `<realm-root>/<env>/<venue>/<account>/`와 `wal/` 하위 디렉터리는 권한 `0700`으로 생성하고, 내부 파일 `wal/realm.wal.jsonl`, `wal/realm.%020d.jsonl`, `snapshot.json`, `realm.lock`(`internal/forward.AcquireFileLock(path, 0o700)` 재사용), `realm.sock`(Unix 도메인 제어 소켓)은 모두 `0600`으로 강제합니다. `realm.sock` 수신 시 OS 피어 자격증명(`peercred_linux.go` stdlib `syscall.GetsockoptUcred` / `peercred_darwin.go` `golang.org/x/sys/unix.GetsockoptXucred`)으로 동일 UID 프로세스 요청만 허용합니다. 크래시 후 잔존한 stale 소켓 파일은 `realm.lock` 획득 직후 `RemoveFile(sockPath)`로 정리한 뒤 `net.ListenUnix`를 바인딩합니다(멀티-`Realm` 프로세스도 전 멤버 `realm.lock` 획득 직후 각 멤버 디렉터리의 `realm.sock`을 모두 바인딩해 어느 멤버에 대한 `emergency-flatten --realm` 호출도 동일하게 라우팅).
  - **멀티-`Realm`/서브계좌 자격증명 해석 & 안전 파일 읽기/쓰기 (`internal/secrets`)**: `internal/secrets`는 `internal/spec`에 하향 의존(`SEC --> SPEC`)하며 공용 안전 파일 API `ReadSecureFile(path string, maxBytes int64) ([]byte, error)`(센티넬 `ErrSecretFilePermission`·`ErrSecretFileSymlink`·`ErrSecretFileInodeChanged`·`ErrSecretFileTooLarge`, `0600`+심볼릭 링크 거부+`os.SameFile` inode 검증), `WriteTokenCacheFile(path string, data []byte) error`(KIS OAuth 토큰 캐시 전용 — 파일명 규약 `kis_token.json` 또는 `kis_token_*.json` 내부 검증 + `archcheck` 호출자 `internal/venue/kis` 한정, `0600`/`0700` 원자 기록), 그리고 `secrets.Store.ResolveVenueCreds(realm spec.Realm, marketType spec.MarketType) (VenueCreds, error)`를 제공합니다(`type VenueCreds struct { KISAppKey, KISAppSecret, KISAccountNo, KISProdCode, BinanceAPIKey, BinanceAPISecret, HLAgentPrivateKey, HLAccountAddress, HLVaultAddress string }`, 모든 비밀 필드 마스킹 `String()`/`GoString()` 구현). `AccountID`를 대문자 영숫자+밑줄(`<ACC>`)로 정규화해 격리 조회하며 계좌·환경 간 암묵 폴백은 금지(누락 시 fail-closed):
    - 기본 계좌(`AccountID == "default"`): `VenueID == "KRX"`는 KIS 어댑터 접두사 `KIS_{PAPER|LIVE}_{APP_KEY,APP_SECRET,ACCOUNT_NO,PROD_CODE}`로 매핑하며, `BINANCE_{PAPER|LIVE}_{SPOT|PERP}_{API_KEY,API_SECRET}`(`marketType`으로 `SPOT`/`PERP` 선택; 단일 마켓 폴백 `BINANCE_{PAPER|LIVE}_{API_KEY,API_SECRET}`), `HYPERLIQUID_{PAPER|LIVE}_{AGENT_PRIVATE_KEY,ACCOUNT_ADDRESS,VAULT_ADDRESS}`(`VAULT_ADDRESS`는 볼트/서브계좌 선택)을 조회합니다.
    - 명명 멀티계좌/서브계좌(`AccountID != "default"`, 예: Binance Spot Testnet `spot_main` + Futures Testnet `perp_main`): `VenueID == "KRX"` → `KIS_{PAPER|LIVE}_<ACC>_*`, `BINANCE` → `BINANCE_{PAPER|LIVE}_ACC_<ACC>_{API_KEY,API_SECRET}`(`default`용 `BINANCE_{PAPER|LIVE}_{SPOT|PERP}_*`와 네임스페이스 분리로 `AccountID="spot"|"perp"` 충돌 차단), `HYPERLIQUID` → `HYPERLIQUID_{PAPER|LIVE}_<ACC>_*` 전용 키만 조회합니다.
  - WAL 1행 식별 헤더(메타 헤더 행으로 `crc32c` 미포함; 2행부터 기록되는 `WALRecord`의 첫 `wal_seq = base_seq + 1`)에 `Realm` 식별 메타데이터(`magic: "PARANGSAE_WAL_V2"`, `schema_version: 2`, `env`, `venue`, `account`, `base_seq`, 단일 슬리브 시 `strategy_id`/`canonical_spec_sha256`/`strategy_code_sha256`, KIS 멀티슬리브 시 **`sleeves: map[sleeve_id]{strategy_id, canonical_spec_sha256, strategy_code_sha256}`**)를 기록해 `paper`와 `live` 파일 혼용 또는 상이한 전략·파라미터·코드 버전으로의 비-flat 재기동을 종료코드 `2`로 fail-closed 거부합니다(포지션 0·비종결 주문 0인 flat 마이그레이션만 명시 허용). 또한 단독 `parangsae live --venue <v> --account <a>` 기동 시 해당 `Realm` 디렉터리에 활성 그룹 바인딩 마커 `hedge_group.ref`가 존재하면 종료코드 `2`로 fail-closed 거부해 멀티-`Realm` 정본(`group.wal.jsonl`)·`HaltEpoch` 우회를 차단합니다.
  - 모의(`EnvPaper`)·실거래(`EnvLive`)에서는 `wal == nil`과 직접 어댑터 `SubmitOrder` 호출을 컴파일·`archcheck` 수준에서 제거합니다.
- **Tier 3 ↔ Tier 4 실행 어댑터 포트 계약 (`internal/execution/ports.go`)**: Tier 4 어댑터(`internal/venue/{kis,binance,hyperliquid}`)는 `internal/runtime`·`internal/ledger`를 임포트하지 않고 Tier 0 `internal/spec`과 아래 `internal/execution` 포트 인터페이스만 구현합니다:

  ```go
  package execution

  var (
      ErrOrderNotFound  = errors.New("execution: order not found on venue")
      ErrOrderRejected  = errors.New("execution: order rejected by venue")
      ErrCancelRejected = errors.New("execution: cancel rejected by venue")
  )
  type VenueRejectError struct { Code, Message string; Base error } // Base ∈ {ErrOrderRejected, ErrCancelRejected}
  func (e *VenueRejectError) Error() string
  func (e *VenueRejectError) Unwrap() error

  type SubmitOrderReq struct {
      Realm          spec.Realm
      ClientOrderID  string
      InstrumentID   spec.InstrumentID
      Side           spec.Side
      OrderType      spec.OrderType
      TIF            spec.TimeInForce
      Qty            fixed.Int128
      LimitPrice     fixed.Int128
      StopPrice      fixed.Int128
      MarkPrice      fixed.Int128 // Hyperliquid 등 비-네이티브 OrderMarket→공격적 OrderLimit+TIFIOC 무상태 변환용(네이티브 시장가 지원 시 0 허용)
      MaxSlippageBps fixed.Bps    // 비-네이티브 OrderMarket 변환 상한(기본 50)
      ReduceOnly     bool
      LocateID       string // 선택: 온라인 공매도 대차 확인 ID
      Nonce          uint64 // OnChainCLOBProtocol 단일 논스 직렬화기 할당 값(비-OnChain은 0)
      ExpiresAfterMs uint64 // OnChainCLOBProtocol 필수 expiresAfter UTC ms(비-OnChain은 0)
  }
  type SubmitOrderResp struct { VenueOrderID string; AcceptedAtUs int64 } // KIS는 "<KRX_FWDG_ORD_ORGNO>:<ODNO>" 정규 합성 문자열로 반환·수신(어댑터 내부 분리/조합)
  type CancelOrderReq struct { Realm spec.Realm; InstrumentID spec.InstrumentID; ClientOrderID, VenueOrderID string; Nonce uint64 }
  type QueryOrderReq struct { InstrumentID spec.InstrumentID; ClientOrderID, VenueOrderID string; SubmittedAtUs int64 } // KIS inquire-daily-ccld 주문일(INQR_STRT_DT) 자정 경과 복원용
  type FillReport struct {
      VenueFillID          string // Binance myTrades id / Hyperliquid userFills tid / KIS inquire-daily-ccld 체결번호
      Qty, Price, Fee, Tax fixed.Int128
      FeeAsset             spec.AssetID
      ExecutedAtUs         int64
  }
  type OrderStatusReport struct {
      ClientOrderID, VenueOrderID string
      InstrumentID                spec.InstrumentID // KIS 미귀속 매칭 및 --force-venue-state 취소용
      Side                        spec.Side
      OrderType                   spec.OrderType
      State                       spec.OrderState
      Qty, LimitPrice             fixed.Int128
      FilledQty, AvgFillPrice     fixed.Int128
      Fee, Tax                    fixed.Int128
      FeeAsset                    spec.AssetID
      Fills                       []FillReport // 체결 단위 대사용(제공 시 개별 VenueFillID를 AppliedFillIDs에 기록해 지연 WS 중복 전기 차단)
      CancelReason                string
      CreatedAtUs, UpdatedAtUs    int64
  }
  type VenuePositionReport struct {
      InstrumentID   spec.InstrumentID
      SignedQty      fixed.Int128
      EntryPrice     fixed.Int128
      MarkPrice      fixed.Int128
      MarginMode     spec.MarginMode
      InitialMargin  fixed.Int128 // MarginCross 부트스트랩용(거래소 API 미제공 시 reconcile.go가 MarkPrice 기준 MarginRule.InitialMargin 산출)
      IsolatedLocked fixed.Int128
  }
  type MarkReport struct {
      Price, BidPrice, AskPrice, IndexPrice, UnderlyingRefClose fixed.Int128
      TsUtcUs                                                   int64
      HasBid, HasAsk                                            bool
  }
  type FXReport struct { Rate fixed.Int128; TsUtcUs int64 }
  type AccountBalanceReport struct {
      Cash           map[spec.AssetID]fixed.Int128 // D+0 현금(KIS dnca_tot_amt)
      Unsettled      map[spec.AssetID]fixed.Int128
      ProjectedTotal map[spec.AssetID]fixed.Int128 // 선택: KIS T+2 예상 총현금(prvs_rcdl_excc_amt, 매수·매도 미결제 합산)
      Marks          map[spec.InstrumentID]MarkReport
      FX             map[string]FXReport // TsUtcUs == 0 시 Step 2가 nowUs 폴백
  }
  type DowntimeLedgerEvent struct {
      VenueEventID string // 거래소 고유 이벤트 ID(멱등 중복 차단용, AppliedLedgerEventIDs[realm] 저장)
      EventKind    string // 11종 고정: "funding"|"corp_action"|"settlement_matured"|"daily_rollover"|"bootstrap"|"external_cashflow"|"interest_settled"|"borrow_fee_settled"|"isolated_collateral_adjusted"|"insurance_clearance"|"liquidation_or_adl"
      InstrumentID spec.InstrumentID
      Asset        spec.AssetID
      Amount       fixed.Int128
      AvailUs      int64
      PayloadJSON  []byte
  }
  type VenueMetaSnapshot struct {
      Listings map[spec.InstrumentID]spec.ListingSpec
      Tradable map[spec.InstrumentID]bool // 활성 유니버스 종목별 거래 가능(Listed/TRADING) 여부
  }
  type SignedTx struct { ClientOrderID string; Nonce, ExpiresAfterMs uint64; RawPayload []byte }
  type AlertEvent struct { Severity, Code, Message string; Realm spec.Realm; HedgeGroupID string; AvailUs int64; Correlation spec.CorrelationEnvelope }

  type ExecutionPort interface {
      FetchVenueMeta(ctx context.Context, ids []spec.InstrumentID) (VenueMetaSnapshot, error) // ReconcileLiveSpecs용
      SubmitOrder(ctx context.Context, req SubmitOrderReq) (SubmitOrderResp, error)
      CancelOrder(ctx context.Context, req CancelOrderReq) error
      QueryOrder(ctx context.Context, req QueryOrderReq) (OrderStatusReport, error) // 미존재 시 ErrOrderNotFound 반환
      QueryOpenOrders(ctx context.Context, ids []spec.InstrumentID) ([]OrderStatusReport, error)
      QueryUnattributedOrders(ctx context.Context, fromUs, toUs int64) ([]OrderStatusReport, error) // KIS 시간창 -10s..+60s 대사용
      QueryAccountState(ctx context.Context, ids []spec.InstrumentID) (AccountBalanceReport, []VenuePositionReport, error)
      QueryDowntimeLedgerEvents(ctx context.Context, fromUs, toUs int64) ([]DowntimeLedgerEvent, error) // Step 2 펀딩·배당·이자·대차·결제 대사
  }
  type FeedEvent struct {
      InstrumentID spec.InstrumentID // 비-종목 팩트(HorizonWatermark 등)는 zero value
      Board        spec.Board        // 동적 KRX 공시 종목(KOSPI/KOSDAQ/ETF) 인턴 등록용
      Fact         timeline.Fact     // InstrumentKey는 단일 스레드 리듀서가 MutableInterner.Intern(InstrumentID, Board)로 바인딩
  }
  type FeedEventSource interface {
      BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]FeedEvent, error) // Step 3 활성 구독별 Warmup 백필
      Stream(ctx context.Context) (<-chan FeedEvent, <-chan error)                                                                               // 실시간 시장·체결 피드
  }
  type ScheduleCancelPort interface { ScheduleCancel(ctx context.Context, ids []spec.InstrumentID, countdownMs int64) error } // Binance USD-M Futures 심볼별 countdownCancelAll 전용 선택 포트
  type SignedOrderPort interface { // Hyperliquid OnChainCLOBProtocol 전용: 논스·expiresAfter는 internal/execution/onchain_clob.go 단일 직렬화기가 소유·주입하고 어댑터는 무상태 EIP-712 서명·브로드캐스트만 수행
      PrepareAndSignOrder(req SubmitOrderReq) (SignedTx, error)
      PrepareAndSignCancel(req CancelOrderReq) (SignedTx, error)
      PrepareAndSignScheduleCancel(nonce, deadlineMs uint64) (SignedTx, error) // 계좌 전체 UTC ms scheduleCancel(WAL RiskControlEvent reason_code="schedule_cancel_dispatched" + Nonce fsync 후 BroadcastSigned)
      BroadcastSigned(ctx context.Context, tx SignedTx) (SubmitOrderResp, error)
  }
  type AlertSink interface { // 아웃오브밴드 운영자 경보 전달(기본: <realm-root>/<env>/alerts/status.json 원자 갱신 + 구조화 slog ERROR; 선택: 외부 감시자/웹훅 훅)
      NotifyAlert(ctx context.Context, ev AlertEvent) error
  }
  type VenuePorts struct {
      Exec           ExecutionPort
      Signed         SignedOrderPort    // Hyperliquid OnChainCLOBProtocol 전용(타 거래소 nil)
      ScheduleCancel ScheduleCancelPort // Binance USD-M Futures countdownCancelAll 전용(미지원 시 nil)
      Feed           FeedEventSource
  }
  type PortFactory func(realm spec.Realm, marketType spec.MarketType) (VenuePorts, error)
  type MoneyLimit struct { Asset spec.AssetID `json:"asset"`; Amount fixed.Int128 `json:"amount"` }
  type StrategyRuntimeMeta struct {
      Factory          func() runtime.Strategy
      AssetClass       spec.AssetClass
      SelectsByFilings bool
      Expected         forward.ExpectedCodeVersions
  }
  type PendingDispatchItem struct {
      BoundIntent       runtime.BoundIntent `json:"bound_intent"`
      DispatchHaltEpoch uint64              `json:"dispatch_halt_epoch"`
      BarrierAvailUs    int64               `json:"barrier_avail_us"`
  }
  type SleeveQueueWALPayload struct {
      Op            string               `json:"op"` // "enqueue" | "pop" | "drop"
      Item          *PendingDispatchItem `json:"item,omitempty"`
      ClientOrderID string               `json:"client_order_id,omitempty"`
      Reason        string               `json:"reason,omitempty"`
  }
  type SingleRealmConfig struct {
      Realm               spec.Realm
      RealmRoot, SpecDir  string
      StrategyID          string
      AssetClass          spec.AssetClass
      SelectsByFilings    bool
      StrategyFactory     func() runtime.Strategy
      AssetSpecProvider   spec.AssetSpecProvider
      ExpectedVersions    forward.ExpectedCodeVersions
      ReceiptPath         string // --mode=live 필수, --mode=paper 선택
      TrialLogPath        string
      ReportingCurrency   spec.AssetID
      BarInterval         string
      Universe            []spec.InstrumentID
      Boards              map[spec.InstrumentID]spec.Board
      DetailTy            []string // KRX OpenDART 공시 전략용 세부유형 필터(빈 슬라이스 시 공시 피드 미구독)
      CacheDir            string   // OpenDART 문서 캐시 디렉터리
      MaxOrderNotional    *MoneyLimit // FXRate 환산 비교(nil 시 --mode=paper 비활성, --mode=live 필수)
      MaxDailyLoss        *MoneyLimit // FXRate 환산 비교(nil 시 --mode=paper 비활성, --mode=live 필수)
      MaxSlippageBps      fixed.Bps   // 단일-Realm 비-네이티브 OrderMarket→OrderLimit+TIFIOC 변환 상한(기본 50)
      CashTolerance       map[spec.AssetID]fixed.Int128
      PollInterval        time.Duration
      PollTimeout         time.Duration
      Once                bool
      BootstrapFromBroker bool
      ResetHalt           bool
      PortFactory         PortFactory
      AlertSink           AlertSink
  }
  type MultiSleeveLiveConfig struct {
      Realm               spec.Realm
      RealmRoot, SpecDir  string
      SleevesConfigPath   string
      CacheDir            string                         // OpenDART 공시 슬리브용 문서 캐시 디렉터리
      StrategyMeta        map[string]StrategyRuntimeMeta // StrategyID -> Factory/AssetClass/SelectsByFilings/ExpectedVersions
      CashTolerance       map[spec.AssetID]fixed.Int128
      PollInterval        time.Duration
      PollTimeout         time.Duration
      Once                bool
      BootstrapFromBroker bool
      ResetHalt           bool
      PortFactory         PortFactory
      AlertSink           AlertSink
  }
  type HedgeGroupLiveConfig struct {
      Env                 spec.Env
      RealmRoot, SpecDir  string
      HedgeGroupPath      string
      StrategyID          string
      AssetClass          spec.AssetClass
      SelectsByFilings    bool
      StrategyFactory     func() runtime.Strategy
      AssetSpecProvider   spec.AssetSpecProvider
      ExpectedVersions    forward.ExpectedCodeVersions
      ReceiptPath         string
      TrialLogPath        string
      CashTolerance       map[spec.AssetID]fixed.Int128
      PollInterval        time.Duration
      PollTimeout         time.Duration
      Once                bool
      BootstrapFromBroker bool
      ResetHalt           bool
      PortFactory         PortFactory
      AlertSink           AlertSink
  }
  type DissolveConfig struct {
      Env            spec.Env
      RealmRoot      string
      SpecDir        string
      HedgeGroupPath string
      PortFactory    PortFactory
  }
  type EmergencyFlattenRequest struct {
      RealmRoot         string // 단일·그룹·전 멤버 디렉터리 일관 해석용 루트 경로
      Realm             spec.Realm
      MarketType        spec.MarketType // BINANCE 단독 --force-venue-state 또는 빈 interned_instruments 오프라인 청산 시 필수(spot|perp, 미지정 시 종료코드 2); KIS는 marketType 무관 단일 KIS 포트 반환
      HedgeGroupPath    string          // hedge_group.ref 존재 시 필수
      SpecDir           string
      AssetSpecProvider spec.AssetSpecProvider // 선택(Phase 3b HYPERLIQUID는 hlmargin.NewProvider() 주입 — 오프라인 Step 2 WAL 리플레이 마진 정합)
      ReduceOnly        bool // false 거부
      MaxSlippageBps    fixed.Bps
      ForceVenueState   bool // 오프라인 WAL 손상 시 거래소 실잔고 강제 청산(데몬 응답 시 거부)
      Timeout           time.Duration
      PortFactory       PortFactory // Tier 5 cmd 주입(Tier 3→Tier 4 역의존 차단)
      AlertSink         AlertSink
  }
  type EmergencyFlattenResult struct { FlattenedOrders int; RemainingPositions map[spec.Realm]int; OfflinePath bool }
  type MultiSleeveReplayConfig struct {
      BaseSnapshotPath  string
      Registry          *spec.Registry
      SleevesConfigPath string
      StrategyFactories map[string]func() runtime.Strategy // StrategyID -> func() runtime.Strategy
  }
  type MultiSleeveReplayResult struct {
      PhysicalGL   ledger.GLSnapshot
      SleeveStates map[string]runtime.StateSnapshot
      FinalWALSeq  uint64
      RollingHash  runtime.Hash32
  }
  type UnderlyingImbalanceState struct {
      State              string       `json:"state"` // "CoordIdle" | "CoordGuardedWait" | "CoordNeutralizing" | "CoordEscalated"
      GraceDeadlineUtcUs int64        `json:"grace_deadline_utc_us"`
      RelaxStep          int          `json:"relax_step"`
      NetDelta           fixed.Int128 `json:"net_delta"`
      Reason             string       `json:"reason"`
  }
  type CoordinatorSnapshot struct {
      HedgeGroupID               string                              `json:"hedge_group_id"`
      EntryHalted                bool                                `json:"entry_halted"`
      EntryHaltReason            string                              `json:"entry_halt_reason"`
      State                      string                              `json:"state"`
      FailingRealm               string                              `json:"failing_realm"`
      GraceDeadlineUtcUs         int64                               `json:"grace_deadline_utc_us"`
      DeleverageRelaxStep        int                                 `json:"deleverage_relax_step"`
      GroupDailyBaseline         runtime.DailyPnLBaseline            `json:"group_daily_baseline"`
      ImbalancesByUnderlying     map[string]UnderlyingImbalanceState `json:"imbalances_by_underlying"`
      ConfirmedDeltaByUnderlying map[string]fixed.Int128             `json:"confirmed_delta_by_underlying"`
      KnownBaseFeeDust           map[string]fixed.Int128             `json:"known_base_fee_dust"`
      Reason                     string                              `json:"reason"`
  }
  type MultiRealmReplayConfig struct {
      BaseSnapshotPath  string
      Registry          *spec.Registry
      HedgeGroupPath    string
      StrategyFactory   func() runtime.Strategy
      AssetSpecProvider spec.AssetSpecProvider
  }
  type MultiRealmReplayResult struct {
      State            runtime.StateSnapshot
      CoordinatorState CoordinatorSnapshot
      FinalWALSeq      uint64
      RollingHash      runtime.Hash32
  }
  func OpenForensic(dir, baseSnapshotPath string, interner spec.MutableInterner) (runtime.FactSource, error)
  func ReplayMultiSleeveForensic(dir string, cfg MultiSleeveReplayConfig) (MultiSleeveReplayResult, error)
  func ReplayMultiRealmForensic(dir string, cfg MultiRealmReplayConfig) (MultiRealmReplayResult, error)
  func RunLiveSingleRealm(ctx context.Context, cfg SingleRealmConfig) error // BINANCE 단일 Realm은 cfg.Universe에서 단일 marketType(spot|perp)을 도출하며 혼합 시 종료코드 2 fail-closed 거부
  func RunLiveMultiSleeve(ctx context.Context, cfg MultiSleeveLiveConfig) error
  func RunLiveHedgeGroup(ctx context.Context, cfg HedgeGroupLiveConfig) error
  func DissolveHedgeGroup(ctx context.Context, cfg DissolveConfig) error
  func RunEmergencyFlatten(ctx context.Context, req EmergencyFlattenRequest) (EmergencyFlattenResult, error)
  ```

- **Phase 2a KIS 공유 계좌 다중 슬리브 합성 (`reducer_live.go`) & `--sleeves-config` JSON 스키마**:
  - `parangsae live --sleeves-config <file>`은 KIS `MarginCashOnly` 공유 `Realm`에 N개 이종 전략 슬리브(예: ETF 바 전략 + 공개매수 공시 전략)를 동시 등록합니다(`DisallowUnknownFields()` 엄격 파싱, `strategy_id`는 영수증 정본 `StrategyID` 사용, `detail_ty`는 OpenDART 공시 세부유형 코드 목록 예 `["D004","B001"]`, 동적 KRX 종목은 4-세그먼트 `:<board>` 필수):

    ```json
    {
      "sleeves": [
        {
          "sleeve_id": "etf_cta",
          "strategy_id": "kr_etf_cta_v1",
          "receipt_path": "./receipts/kr_etf_cta_v1.json",
          "trial_log_path": "",
          "reporting_currency": "KRW",
          "bar_interval": "1d",
          "universe": ["KRX:etf:069500:ETF", "KRX:etf:148070:ETF"],
          "detail_ty": [],
          "allocated_capital": { "asset": "KRW", "amount": "50000000" },
          "max_order_notional": { "asset": "KRW", "amount": "10000000" },
          "max_daily_loss": { "asset": "KRW", "amount": "2000000" }
        }
      ]
    }
    ```

    (`--mode=live` 시 각 항목의 `receipt_path`는 필수입니다. `--sleeves-config`와 `--bootstrap-from-broker=true`를 함께 지정한 빈 `Realm` 초기 적재 시에는 `Σ allocated_capital <= broker SettledCash`를 검증해 초과 시 종료코드 `2`로 거부하며, 잉여 현금은 `SYSTEM`에 잔류합니다.)

  - `--mode=paper`/`--mode=live` 영수증 정책과 플래그 상호 배타 규칙은 [주요 CLI 검증·배타 규약](#v2-cli-서브커맨드-플래그-및-종료코드-규약)의 단일 정본을 따릅니다.
  - **물리 `GL Control` vs 슬리브별 독립 `RuntimeState` 투영 & 결정론적 평가 순서**: `internal/execution/reducer_live.go`는 Phase 1 `internal/runtime`을 수정하지 않고 (1) 물리 계좌 정본 `GL Control` 1개(`snapshot.json` `accounts[realm]`, `SYSTEM` + 전 슬리브 합계 보존)와 (2) 슬리브당 1개 독립 `runtime.RuntimeState`(잔여주 비상청산 호스팅용 무동작 `Strategy`가 장착된 수동 `sleeves["SYSTEM"]` 포함; `snapshot.json` `sleeves[sleeve_id].runtime_state`에 개별 `GLSnapshot`·`DailyBaselines`·`HaltedRealms`/`HaltReasons`·`RollingHash` 영속화)를 분리 유지합니다. `"bootstrap"` `"LEDGER_EVENT"` 적용 시 물리 `GL Control`은 브로커 전체 잔고와 `SYSTEM -> Sleeve` 배분을 전기하고, 각 슬리브의 독립 `RuntimeState`에는 **오직 자기 `SleeveID`에 귀속된 `allocated_capital`·로트·주문만 투영**해 타 슬리브·`SYSTEM` 현금 이중 계상을 차단합니다. 동일 시장 팩트·의사결정 배리어 수신 시 **항상 `SleeveID` UTF-8 사전순 오름차순**으로 각 슬리브의 `Step`과 `SleeveGuard`를 결정론적으로 평가하며, 포렌식 재현 진입점은 `ReplayMultiSleeveForensic(dir string, cfg MultiSleeveReplayConfig) (MultiSleeveReplayResult, error)`로 고정합니다.
  - **GL-First 기업행동·원천징수·이자·계좌 단위 원장 이벤트 배분 및 복합 멱등키**: KIS 비가법적 기업행동(`102`–`108`·`110`), 원천징수 절사(세액 `ceil`·순배당 `floor`, 잔차 `SYSTEM`), 유휴이자(`floor`, 잔차 `SYSTEM`), 계좌 단위 `"LEDGER_EVENT"` 3종에 대해 `sleeve_subledger.go`가 물리 `GL Control` 총량(멱등키 `<VenueEventID>`) 확정 후 슬리브별 `"LEDGER_EVENT"`(`Correlation.SleeveID`, 복합 멱등키 **`<VenueEventID>:<SleeveID>`**, `*timeline.CorpActionAllocationOverride`/`SettledOverride`)로 각 슬리브 `Step`에 주입·WAL 기록해 `Σ(Sleeve Subledgers + SYSTEM) == GL Control (0-ULP)` 및 `ReplayMultiSleeveForensic`을 유지합니다: (a) `"settlement_matured"`는 만기 `PendingSettlement`를 `(MaturityAvailUs, SleeveID, ID)` FIFO 배분 후 잔여액을 `"SYSTEM"`(부트스트랩 `UnsettledCash` 이내; 초과 시 `HaltManual` + `AlertSink`) 귀속; (b) `"external_cashflow"`는 전액 `"SYSTEM"` 귀속(출금 `|Delta| > SettledCash(SYSTEM)` 시 `HaltManual` + `AlertSink`); (c) `"borrow_fee_settled"`는 공매도 보유 슬리브(UTF-8 `SleeveID`순)에 `max(ShortLiability, ShortMV)` 비례 telescopic `MulDivFloor`(`Σ == totalFee`, `"SYSTEM"` `0`; 보유 0개 시 `HaltManual` + `AlertSink`) 배분. `SleeveTransferClearing` 수량 이관 시 기여 슬리브(`-transferMV`)·`SYSTEM`(`+transferMV`)에 `"baseline_cashflow_adjust"`(`BaselineCashFlowAdjustPayload`, `GLControl` 무변경)를 주입해 `NetExternalCashFlowToday`를 시가 보정합니다.
  - **라이브 OpenDART 공시·기업행동 피드 & 멀티플렉싱 (CUJ 3 시나리오 A)**: `internal/ingest/opendart/live_feed.go`가 실시간 공시 목록 폴링, 문서 재시도, 정정(`Supersedes`) 체인 재연결 및 캐시 저장(`CacheDir`)을 수행해 `execution.FeedEventSource`를 구현합니다. KRX `FeedEventSource`(`Stream`·`BackfillRange`)는 원장 정산 전용 `"LEDGER_EVENT"`(`FactFlagCorpActionSettled`)와 분리해 권리락일 시점의 미플래그 시장 `FactCorpAction`을 `Strategy.OnFact`/`OnWarmupFact`용으로 공급함으로써 온라인·`ForensicReplay` 실행에서도 KRX 월간 ETF 전략 8종의 분할·배당·상폐 보정이 1회 결정론적으로 반영되도록 보장합니다. Tier 5 `cmd/parangsae/live_ports.go`의 `PortFactory`가 `--detail-ty`(또는 `--sleeves-config` 내 비어 있지 않은 `detail_ty`)가 설정된 KRX 실행 시 KIS 시세 `FeedEventSource`와 OpenDART 공시 `FeedEventSource`를 단일 멀티플렉스 `FeedEventSource`로 합성해 `VenuePorts.Feed`에 주입합니다.
  - **교차 주문 사전 차단(`sleeve_guard.go`), 동방향 `ODNO` 직렬화 큐 & 동시 전기**: 동일 `Realm`·동일 `InstrumentID`에 대해 (a) `SideBuy`는 타 전략 슬리브가 숏 포지션 또는 미체결 매도 주문을 보유 중일 때 차단하고, (b) `SideSell`은 타 전략 슬리브가 미체결 매수 주문을 보유 중이거나, 신규 공매도 진입분(`OrderQty > ownLongQty`)이 포함되어 있고 타 전략 슬리브가 롱 포지션 또는 미체결 매수 주문을 보유 중일 때 차단합니다(타 슬리브가 롱 포지션만 보유하고 미체결 매수 주문이 없는 상태에서 자기 보유 로트 이내 `OrderQty <= ownLongQty` 매도는 허용; `SYSTEM` 잔여주 역시 타 슬리브 자기 로트 매도를 차단하지 않음). 거부 시 합성 `OrderReject`와 `RiskControlEvent(ControlSource=ControlSourceSleeveGuard)`를 `Step`에 재투입하고 통합 WAL에 기록합니다.
    - *동방향 미할당 `ODNO` 결정론적 직렬화 큐 (`PendingDispatchQueue`)*: KIS OpenAPI가 `ClientOrderID` 제출을 미지원해 응답 유실 시 시간창(`-10s..+60s`) 미귀속 대사가 후보 `>= 2`건이면 fail-closed `Halt`가 발생합니다. 공유 ETF 유니버스 동기 리밸런싱 시 2번째 슬리브 주문이 체계적으로 거부되지 않도록, 타 슬리브가 동일 `InstrumentID`에 `ODNO` 미할당 인플라이트 주문(`StateDispatching`/`StateUnknownSubmit`)을 보유 중이면 동방향 후행 `BoundIntent`는 `internal/execution` 전용 `PendingDispatchQueue`(`snapshot.json` `"pending_dispatch_queue": []PendingDispatchItem` 및 `WALRecord.kind == "SLEEVE_QUEUE"` [`SleeveQueueWALPayload`] 영속화, `SleeveID` UTF-8 오름차순, `dispatch_halt_epoch`·`barrier_avail_us` 포함)에 적재하고 네 규칙을 강제합니다:
      1. *배리어 결정론적 스킵 & 반대·종료 폐기*: `FactHorizonWatermark(FactFlagDecisionBarrier)` 시점에 `hasUnassignedODNO(sleeve) || hasPendingQueueItem(sleeve)`가 참인 슬리브는 미영속 RAM 배리어 버퍼링을 금지하고 **`FactFlagDecisionBarrier` 비트만 해제한 사본**을 `Step`에 투입해 `MarketCausalHorizon`/`LastAvailUs`는 전 슬리브 동일 전진시키되 해당 배리어의 `OnDecision`/`DecisionSeq`만 결정론적으로 **스킵**(다음 정상 배리어에서 재평가, `ReplayMultiSleeveForensic` 동일 조건 스킵으로 시점 역전·`G2` 괴리 차단)합니다. 반대 방향 의도·`Halt`·세션 종료 시 해당 대기 항목은 즉시 폐기합니다.
      2. *비상 일괄 폐기*: `Halt` 발령·`HaltEpoch` 증가·`EmergencyFlatten` 시 `PendingDispatchQueue` 전량을 즉시 폐기하고 각 항목에 합성 `OrderReject(reason_code="halted_before_send")`를 기록합니다.
      3. *선두 팝 조건*: 선행 주문이 `{StateDispatching, StateUnknownSubmit}`을 벗어나는 **모든 전이(`OrderAck`/`OrderReject`/`PartialFill`/`FullFill`/`CancelConfirmed`/`Query*`)** 직후 대기열 선두 의도의 `dispatchHaltEpoch`를 대조해 일치할 때만 꺼냅니다.
      4. *발송 직전 예약 차감 재검증*: 꺼낸 의도를 `PRE_SUBMIT`으로 발송하기 직전에 최신 상태 기준으로 `SleeveGuard`와 §4.2 정본 예약 차감 공식(매수: `max(0, SettledCash - netShortEncumbrance - ReservedCash)`[`MarketOrderReserveBufferBps`+`FeeReserve` 포함, 공매도 보유 시 `FreeMargin` 병행], 매도: `max(0, PositionInventory - LockedQty - OpenSellWorkingQty)`)을 재검증해 미충족 시 합성 `OrderReject`로 종결합니다.

      이로써 `internal/runtime` 무변경([D9](#resolved-design-decisions))과 `ReplayMultiSleeveForensic` 0-ULP 재현을 동시에 충족합니다. 정상 체결은 `(Realm, SleeveID, InstrumentID)` 로트 풀을 통해 Subledger와 `GL Control`에 동시 전기합니다.

#### 6.2 통합 WAL (`WAL-First`), 크래시 안전 인과 복구, 컴팩션, 워치독 & 비상 청산

- **단일 통합 WAL (`WAL-First`), 크래시 안전 인과 복구, 동기 세이프포인트 컴팩션 및 논블로킹 리듀서**:
  - **공용 프레이밍 추가 로그 프리미티브 (`internal/execution/framed_log.go`)**: 기존 `legacy (v1)` `internal/execution/wal.go`의 torn-tail 스캐너를 일반화해 단일-`Realm` 통합 WAL(`wal/realm.wal.jsonl` + 회전 `wal/realm.%020d.jsonl`)과 Phase 2b 멀티-`Realm` 통합 WAL(`wal/group.wal.jsonl` + 회전 `wal/group.%020d.jsonl`)이 식별 헤더 검증, `crc32c`, torn-tail 절단·격리, 단일 `Flush + fsync`, 세그먼트 회전(로드 시 `uint64` 숫자 파싱 정렬)을 공유합니다.
  - **단일 통합 WAL / 스냅샷 / IPC 와이어 스키마 및 무결성 해시 규약**:
    - `WALRecord` JSON 스키마(끝 행 불완전 JSON/CRC 불일치만 torn-tail로 감지·격리, 중간 손상은 fail-closed 중단):

      ```json
      {
        "wal_seq": 1001,
        "ingest_seq": 5024,
        "ts_utc_us": 1766534400000000,
        "kind": "FACT | PRE_SUBMIT | EVENT | FILL | LEDGER_EVENT | HALT | COORD | SLEEVE_QUEUE",
        "correlation": { "realm": "...", "sleeve_id": "...", "instrument_id": "...", "decision_time_us": 1766534400000000, "intent_id": "...", "client_order_id": "...", "venue_order_id": "...", "venue_fill_id": "...", "journal_entry_id": "..." },
        "state_before": "StateAcked",
        "state_after": "StateCancelPending",
        "payload_json": {},
        "crc32c": 0
      }
      ```

      - *`kind`별 기록·입도, 인턴 영속성 및 `Query*`→팩트 매핑*: `"FACT"` 레코드의 `payload_json`은 항상 정규 `"instrument_id"`·`"board"` 문자열(비-종목 팩트는 빈 문자열)을 포함해, `OpenForensic`과 Step 1 재기동 리플레이가 `MutableInterner.Intern(instrumentID, board)`로 동적 KRX 공시 종목의 `InstrumentKey`·`BoardFor`까지 결정론적으로 복원하도록 보장합니다. 분·시간·일봉 라이브 전략(`NG4`)은 바/의사결정 경계 시장 팩트와 주기적 마크/FX 스냅샷을 `"FACT"`로 기록하며(고빈도 원시 L2 틱 델타는 L2 전략 명시 활성화 시에만 기록), 이 중 **저빈도 상태 전이 시장 팩트(`Disclosure`, `CorpAction`, `UniverseStatus`, 일봉 `Bar`)는 `Flush + fsync` 대상에 포함**해 크래시 시 공시 정정·철회 유실을 방지하고, 장중 분봉·호가 팩트는 버퍼링 기록합니다. 실행·대역외 제어 **12종**은 `"PRE_SUBMIT"`/`"EVENT"`/`"FILL"`/`"HALT"`로, Phase 2b Coordinator 전이는 `"COORD"`로 기록합니다. Step 2 대사의 5종 `Query*` FSM 이벤트는 **12종** 실행 팩트에 1:1 매핑해 기록·재생합니다(`QueryWorking` → `timeline.FactOrderAck` [+ 부분체결 시 `timeline.FactOrderFill`], `QueryFilled` → `timeline.FactOrderFill`, `QueryCanceled` → `timeline.FactOrderCancel`, `QueryRejected` → `timeline.FactOrderReject`, `QueryNotFound` → `timeline.FactOrderReject(reason_code="query_not_found")`).
      - *`"LEDGER_EVENT"` 12종 1:1 `timeline.Fact` 디코딩 규약*:

        | `EventKind` | 매핑 `timeline.Fact` | 특수 조건 |
        | :--- | :--- | :--- |
        | `"funding"` | `FactFundingRate` + `FactFlagFundingSettledOverride` | 확정 `SettledCashflow` 및 선택적 `ControlMeta.VenueEventID` 포함 |
        | `"corp_action"` | `FactCorpAction` + `FactFlagCorpActionSettled` | `AllocationOverride` 및 선택적 `ControlMeta.VenueEventID` 포함(원장 정산 전용) |
        | `"settlement_matured"` | `FactRiskControlEvent("settlement_matured")` | `SettlementMaturedPayload` → `GLControl.ApplySettlement(Asset, SettledOverride)` 실행(부트스트랩 `UnsettledCash` 정산 + 매칭 `PendingSettlement` FIFO 차감) |
        | `"daily_rollover"` | `FactRiskControlEvent("daily_rollover")` | `DailyRolloverPayload`로 일일 기준선 갱신 |
        | `"bootstrap"` | `FactRiskControlEvent("bootstrap")` | `--bootstrap-from-broker=true` 빈 `Realm` 전용(기존 `snapshot.json`/WAL 존재 시 거부, `false`에서 잔고 불일치 시 종료 `2`). 브로커 `QueryOpenOrders == 0` 필수(미체결 존재 시 종료 `2`). KIS(`ProjectedTotal` 제공)는 결제 완료 비음수 현금(`Cash[a] == ProjectedTotal[a] >= 0`)만 허용해 미결제 T+0/T+1 매수·매도 또는 미수금(`ProjectedTotal < 0`) 시 종료 `2`로 거부(`SettledBalances = Cash`, `UnsettledBalances = 0`); 타 거래소는 `SettledBalances = Cash`, `UnsettledBalances = Unsettled`(`MarginCross`는 `VenuePositionReport.InitialMargin`으로 `walletBalance` 분할, API 미제공 시 `MarkPrice` 기준 `MarginRule.InitialMargin` 산출) |
        | `"external_cashflow"` | `FactRiskControlEvent("external_cashflow")` | `SettledCash`/`PaidInCapital`·`NetExternalCashFlowToday` 갱신; 양(+)의 입금 시 `(VenueID, MarketTypeSet)`별 원통화 상한 및 합산 `PaidInCapital(ReportingCurrency) <= InitialCapitalReporting` 동시 재검증(초과 시 `HaltCapitalCap` + `AlertSink`) |
        | `"baseline_cashflow_adjust"` | `FactRiskControlEvent("baseline_cashflow_adjust")` | `BaselineCashFlowAdjustPayload`로 `GLControl` 무변경, `DailyBaselines[realm].NetExternalCashFlowToday`만 보정(KIS 멀티슬리브 `SleeveTransferClearing` 전용) |
        | `"interest_settled"` | `FactRiskControlEvent("interest_settled")` | `InterestPosting.SettledOverride`로 브로커·GL-First 이자 정산 |
        | `"borrow_fee_settled"` | `FactRiskControlEvent("borrow_fee_settled")` | `BorrowFeePosting.SettledOverride`로 브로커 대차수수료 정산 |
        | `"isolated_collateral_adjusted"` | `FactRiskControlEvent("isolated_collateral_adjusted")` | `IsolatedCollateralPayload`로 격리 담보 추가/회수 |
        | `"insurance_clearance"` | `FactRiskControlEvent("insurance_clearance")` | `InsuranceClearancePayload`로 교차마진 파산 보험기금 보전(예: Binance `INSURANCE_CLEAR`) + `HaltLiquidation` |
        | `"liquidation_or_adl"` | `FactLiquidationOrADL` (`ControlMeta.VenueEventID` 멱등) | 다운타임 거래소 주도 강제청산·ADL(Binance `GET /fapi/v1/forceOrders`·`allOrders`, Hyperliquid `userFillsByTime` `liquidation != null`) 복구 + `HaltLiquidation` 및 Phase 2b Coordinator 즉시 재평가 |

      - *`crc32c` 프리이미지*: `crc32c: 0`으로 설정한 레코드를 `forward.CanonicalJSONBytes`로 직렬화한 바이트에 `crc32.MakeTable(crc32.Castagnoli)` 체크섬을 계산합니다.
    - `snapshot.json` 스키마(`StateSnapshot`/`GLSnapshot`과 1:1 정합 — 단일-`Realm`은 `accounts` 1항목·`last_nonce_by_venue: {}`·`coordinator: null`, Phase 2b 멀티-`Realm`은 전 멤버 `accounts` + §6.1 `CoordinatorSnapshot` 포함; `sha256` 프리이미지는 `sha256: ""`으로 설정한 전체 스냅샷을 `forward.CanonicalJSONBytes`로 직렬화한 바이트의 SHA-256 소문자 64-hex):

      ```json
      {
        "schema_version": 2,
        "strategy_id": "kr_etf_cta_v1",
        "canonical_spec_sha256": "<64-hex>",
        "strategy_code_sha256": "<64-hex>",
        "snapshot_wal_seq": 10000,
        "saved_at_utc_us": 1766534400000000,
        "interned_instruments": [
          { "key": 1, "instrument_id": "KRX:etf:069500", "board": "ETF" }
        ],
        "accounts": {
          "live/KRX/default": {
            "balances": {},
            "open_lots": [],
            "short_lots": [],
            "pending_settlements": [],
            "locked_qty": {},
            "entitlement_specs": {},
            "last_interest_accrual_us": { "KRW": 1766534400000000 },
            "last_borrow_accrual_us": {},
            "next_seq": 42
          }
        },
        "sleeves": {},
        "daily_pnl_baselines": {
          "live/KRX/default": { "rollover_date": "2026-12-24", "rollover_ts_utc_us": 1766502000000000, "equity_rollover": "100000000", "net_external_cashflow_today": "0", "daily_loss_breached": false }
        },
        "last_reconciled_ledger_us": { "live/KRX/default": 1766534400000000 },
        "ledger_prune_watermark_us": { "live/KRX/default": 1765324800000000 },
        "last_fact_avail_us_by_instrument": { "KRX:etf:069500": { "bar": { "last_avail_us": 1766534400000000, "seen_discriminators": [] } } },
        "pending_dispatch_queue": [],
        "decision_seq": 120,
        "external_order_seq": 0,
        "last_ingest_seq": 5024,
        "last_avail_us": 1766534400000000,
        "last_causal_horizon_us": { "KRX": 1766534400000000 },
        "last_nonce_by_venue": {},
        "last_marks": { "KRX:etf:069500": { "price": "35000", "ts_utc_us": 1766534400000000 } },
        "last_fx": { "USD/KRW": { "rate": "1400", "ts_utc_us": 1766534400000000 } },
        "working_orders": {},
        "recently_terminal_orders": {},
        "applied_fill_ids": {},
        "applied_ledger_event_ids": { "live/KRX/default": {} },
        "strategy_snapshot_b64": "",
        "halted_realms": { "live/KRX/default": false },
        "halt_reasons": { "live/KRX/default": 0 },
        "halt_epoch": 0,
        "rolling_hash": "<64-hex>",
        "coordinator": null,
        "sha256": "<64-hex>"
      }
      ```

      (`sleeves`는 단일 슬리브 모드에서 `{}`이며, KIS `--sleeves-config` 멀티슬리브 모드에서 `map[sleeve_id]{strategy_id, canonical_spec_sha256, strategy_code_sha256, runtime_state}`로 각 슬리브의 독립 `StateSnapshot`과 코드·스펙 해시를 영속화하고 `applied_fill_ids` 각 항목은 `{"fill_ids": [...], "venue_order_id": "...", "terminal_at_us": 0}` 구조로 직렬화합니다.)

    - `realm.sock` IPC 메시지(1줄 JSON 요청 → 1줄 JSON 응답):
      - 요청(Request):

        ```json
        {"cmd": "EMERGENCY_FLATTEN", "reduce_only": true, "max_slippage_bps": 50, "timeout_ms": 30000, "request_id": "req-001"}
        ```

      - 응답(Response):

        ```json
        {"ok": true, "flattened_orders": 2, "remaining_positions": {"live/KRX/default": 0}, "error": ""}
        ```

  - **단일 원자 `Flush + fsync` Persist-Before-Apply 커밋 경계 (불법 WAL 레코드 차단·아웃바운드 백프레셔·`HaltEpoch` 와이어 펜스)**:
    - 모든 외부 유입 비-`"FACT"` 이벤트(`EVENT` | `FILL` | `LEDGER_EVENT` | `HALT` | `COORD`)는 **WAL 기록 전 순수 `ApplyTransition`·유효성 dry-run을 수행**합니다(`st.OrderIncludingTerminal`, `st.HasAppliedFill`, `st.HasAppliedLedgerEvent` 경량 조회 사용; `FSMEvQueryNotFound`의 `WALRecord.state_after`는 `Step`과 동일하게 `wo.NotFoundCount+1 >= 2 && meta.WindowElapsed` 가드로 `StateRejected` vs `StateUnknownSubmit` 산출). 불법 전이 또는 수량 불변식 위반(예: `StateRejected` 직후 지연 체결, 프루닝 이후 지연 `OrderAck`, `FactOrderFill`의 `meta.Qty <= 0` 또는 `wo.FilledQty + meta.Qty > wo.Qty` 초과 체결)이 감지되면 원본 불법 이벤트를 WAL에 커밋하지 않고 **`RiskControlEvent(reason_code="venue_protocol_anomaly")` (`HaltManual`) + `AlertSink` 경보**로 격리 기록해 Step 1 재기동 리플레이와 오프라인 비상청산의 불법 WAL 레코드 루프를 차단합니다. 사전 검증을 통과한 정상 이벤트는 단일 WAL 파일에 기록하고 **단 1회의 `Flush + fsync`가 성공한 직후에만** `internal/runtime.Step`에 적용합니다(persist-before-apply). 정상 24/7 운용 중에도 주기적 원장 이벤트 폴링 및 WS 정산 동기화가 완료될 때마다 `last_reconciled_ledger_us[realm]`을 단조 전진시켜 장기 무재기동 세션에서도 `applied_ledger_event_ids`가 컴팩션마다 정상 프루닝되도록 보장합니다.
    - 전략이 방출한 신규 리스크 증가 `BoundIntent`(`Action == IntentSubmit && !ReduceOnly`) 역시 `Step`이 `workingOrders`를 미리 변경하지 않습니다. `PRE_SUBMIT` `Flush + fsync` 전 두 조건을 확인합니다:
      1. *디스크 잔여 용량 워터마크*: `min_free_bytes`(기본 `1 GiB`) 미만이면 신규 진입을 차단하고 긴급 경보를 발송해 `ENOSPC`를 예방합니다.
      2. *아웃바운드 워커 큐 여유*: 큐가 포화 상태이면 `PRE_SUBMIT`을 기록하지 않고 WAL 영속 논리 거부 `RiskControlEvent(reason_code="outbound_queue_full")` + 신규 주문 합성 `OrderReject(reason_code="outbound_queue_full")`로 전환합니다. `IntentCancel` 및 `ReduceOnly` 주문은 아웃바운드 전용 우선 레인/예약 슬롯을 사용해 백프레셔 거부 대상에서 제외하며, 커밋된 `PRE_SUBMIT`과 인바운드 실행 이벤트(`OrderFill`/`OrderAck`/`OrderCancel`)도 드롭하지 않습니다(활성 주문 취소가 예외적으로 사전 거부될 때는 반드시 `OrderCancelReject`만 사용).
    - 여유 확인 통과 시 `Intent` 종류·대상 주문 상태에 따라 정확히 분기합니다:
      1. *신규 주문 (`Action == IntentSubmit`)*: `OrderBookProtocol`은 `PRE_SUBMIT`(`state_after = StateDispatching`, `ControlMeta.SubmittedAtUs` 기록) `Flush + fsync` 확정 직후 `OrderDispatched`를 `Step`에 투입하고 `ExecutionPort.SubmitOrder`를 호출합니다. `OnChainCLOBProtocol`은 `internal/execution/onchain_clob.go`의 단일 논스 직렬화기가 Hyperliquid 단조 밀리초 논스 `nonce = max(uint64(time.Now().UnixMilli()), lastNonce+1)`를 산출하고 거래소 서버 추정 시각 **`estimatedServerMs = nowMs + EstimatedClockOffset/1000`**(`/info`·WS `activeAssetCtx` 타임스탬프 기반; `DefaultClockMarginMs = 10_000`, `MaxClockDriftMs = 30_000` 초과 시 `HaltClockDrift` + `AlertSink`) 대비 거래소 슬라이딩 윈도우 **`[estimatedServerMs - 48h, estimatedServerMs + 24h]`**(밀리초 환산) 범위를 검증(이탈 시 호스트 시계 드리프트로 판정해 즉시 `HaltClockDrift` + `AlertSink` 경보)합니다. 또한 인플라이트 주문의 비상청산 후행 체결 레이스를 차단하기 위해 모든 `OnChainCLOBProtocol` 신규 주문에 짧은 필수 **`expiresAfter = estimatedServerMs + 5000`**(`5s`)을 설정해 `SubmitOrderReq{..., Nonce: nonce, ExpiresAfterMs: expiresAfter}`로 `SignedOrderPort.PrepareAndSignOrder`에 전달합니다. 이어 `PRE_SUBMIT`(`state_after = StateSigned`, `ControlMeta.{SubmittedAtUs, Nonce, ExpiresAfterMs}` 및 `last_nonce_by_venue["HYPERLIQUID"]` 갱신) `Flush + fsync` 확정 직후 `OrderDispatched` 투입 및 `SignedOrderPort.BroadcastSigned`를 호출합니다.
      2. *취소 주문 (`Action == IntentCancel`) — 인플라이트 래치 vs 거래소 취소 발송 분리*:
         - 대상 주문이 **`State ∈ {StateDispatching, StateSigned, StateSubmitted, StateUnknownSubmit}`**(거래소 확인 전 인플라이트)이면 `PRE_SUBMIT`을 기록하지 않고 네트워크 취소도 호출하지 않으며, WAL `"EVENT"`(`timeline.FactOrderDispatched` with `ControlMeta.OrderAction = OrderActionCancel, CancelStage = CancelStageLatched`) 1회 `Flush + fsync` 직후 `Step`에 투입합니다(`Step`은 이를 `FSMEvCancelRequested`로 매핑해 `CancelRequested = true`를 래치하고, 이후 `FSMEvOrderAck`/`FSMEvPartialFill`/`FSMEvQueryWorking` 수신 시 자동으로 `Action = IntentCancel`을 재방출).
         - 대상 주문이 **`State ∈ {StateAcked, StatePartialFill}`**(거래소 확인 완료)이면 `OrderBookProtocol`은 `PRE_SUBMIT`(`CancelStage = CancelStageDispatched`, `state_after = StateCancelPending`) `Flush + fsync` → `Step`(`FSMEvCancelDispatched`) → `ExecutionPort.CancelOrder`를 호출하고, `OnChainCLOBProtocol`은 위 동일 논스 직렬화기로 산출·검증한 `nonce`를 `CancelOrderReq.Nonce`에 주입해 `PrepareAndSignCancel` → `PRE_SUBMIT`(`CancelStage = CancelStageDispatched`, `state_after = StateCancelSigned`, `ControlMeta.Nonce`) `Flush + fsync` → `Step`(`FSMEvCancelDispatched`) → `SignedOrderPort.BroadcastSigned`를 호출합니다.
         - 대상 주문이 이미 취소 진행 중(**`State ∈ {StateCancelPending, StateCancelSigned, StateUnknownCancel}`**)이거나 종결 상태(**`State ∈ {StateFilled, StateCanceled, StateRejected}`**)이면 WAL 기록과 네트워크 호출 없이 멱등 `noop`으로 무시합니다.
    - 모든 신규 주문 아웃바운드 워커 요청에는 발급 시점의 `dispatchHaltEpoch`를 부착하고, 와이어 전송(`SubmitOrder`/`BroadcastSigned`) 직전에 원자적으로 `currentHaltEpoch.Load() == dispatchHaltEpoch`를 대조합니다(불일치 시 와이어를 건드리지 않고 전송을 즉시 중단한 뒤 합성 `OrderReject(reason_code="halted_before_send")`를 리듀서로 회송; **`IntentCancel` 및 모든 대역외 `FactExternalOrderSubmitted(ReduceOnly == true)` [`CoordDeleveraging`, `CoordNeutralizing`, `emergency-flatten`]은 `HaltEpoch` 펜스 예외**).
    - **아웃바운드 포트 에러 fail-closed 분류 규약 (`PRE_SUBMIT` 이후)**: `SubmitOrder`/`BroadcastSigned(submit)`가 반환한 `err != nil`은 `errors.Is(err, ErrOrderRejected)`일 때만 확정 거부 `FactOrderReject`(`StateRejected`)로, 그 외 모든 에러(네트워크·타임아웃·5xx·디코드 오류)는 `FactOrderUnknown(OrderActionSubmit)`(`StateUnknownSubmit`)로 분류합니다. `CancelOrder`/`BroadcastSigned(cancel)`는 `errors.Is(err, ErrCancelRejected)`→`FactOrderCancelReject`, `errors.Is(err, ErrOrderNotFound)`→즉시 `QueryOrder` 대사 트리거, 그 외 모든 에러→`FactOrderUnknown(OrderActionCancel)`(`StateUnknownCancel`)로 분류합니다.
    - `Flush + fsync` 실패(`ENOSPC`/`EIO`) 시에는 선행 메모리 변이가 0건이므로 추가 WAL 쓰기나 네트워크 전송을 전혀 수행하지 않고 인메모리 `HaltEpoch` 래치·긴급 경보 후 **종료코드 `1`로 즉시 중단**합니다.
  - **인과 재기동 복구 & 워밍업 백필 순서**:
    1. **Step 1 (단일 통합 WAL 인과 리플레이 & 컴팩션 크래시 복구)**: 신규 `Realm`/그룹 디렉터리 최초 초기화 시 활성 WAL(`base_seq = 0`) 생성 전 초기 빈 `snapshot.json`(`snapshot_wal_seq = 0`, `sha256`, 초기 `interned_instruments`·빈 상태)을 `WriteFileAtomic(..., 0o600, 0o700)`으로 커밋해 최초 컴팩션 전 크래시·오프라인 `RunEmergencyFlatten`·`OpenForensic`에서도 `snapshot.json`이 항상 존재하도록 보장합니다. 재기동 시 `snapshot.json` 로드(전략 식별자·`sha256` 검증) → **`RuntimeState.Restore` 전 `snapshot.interned_instruments`로 `MutableInterner` 선행 복원** → `RuntimeState.Restore`/`GLControl.Restore`(멀티슬리브 시 물리 GL + 전 `sleeves[].runtime_state`). 활성 WAL(`wal/realm.wal.jsonl`·`wal/group.wal.jsonl`)이 `os.ErrNotExist`(C2a~C2b 크래시)이면 최고 `base_seq` 회전 세그먼트의 마지막 유효 `wal_seq == snapshot_wal_seq`일 때만 `base_seq = snapshot_wal_seq` 빈 WAL 재생성(그 외 fail-closed). 활성 WAL 존재 시 `wal.base_seq <= snapshot_wal_seq` 검증(초과 시 fail-closed) → torn-tail 절단·격리 → `wal_seq > snapshot_wal_seq`를 `ForensicReplay` 단일 패스 재생. **Step 1 리플레이 완료 직후** `onchain_clob.go`가 `lastNonce = max(snapshotNonce, maxReplayedWALNonce)`를, 각 `Realm r`이 `last_reconciled_ledger_us[r] = max(snapshot.last_reconciled_ledger_us[r], state.LedgerPruneWatermarkUs[r] + 14d)`를 복원합니다.
    2. **Step 2 (비종결 `WorkingOrders`·오프라인 원장 전수 대사 & `HaltReconcileUnknown` 한정 해제)**: 리플레이 후 인플라이트 `StateDispatching`/`StateSigned`/`StateSubmitted` 주문은 `StateUnknownSubmit`으로, `StateCancelPending`/`StateCancelSigned` 주문은 `StateUnknownCancel`로 승격해 `OrderUnknown` + `"HALT"`(`ControlMeta.HaltReasonMask = HaltReconcileUnknown`)를 통합 WAL에 `fsync` 기록하고 `HaltEpoch`를 래치합니다. 이어 Step 3 주문 전송 게이트를 열기 **전에**:
       - `ExecutionPort.QueryAccountState`로 최신 마크(`MarkReport` 전체 필드: `Price`, `BidPrice`, `AskPrice`, `IndexPrice`, `UnderlyingRefClose`, `TsUtcUs`, `HasBid`, `HasAsk`)/FX 스냅샷을 선행 수신해 **통합 WAL `"EVENT"`의 `timeline.FactRiskControlEvent(ControlSource=ControlSourceReconcile, ReasonCode="reconcile_mark_snapshot")` 페이로드(`marks`/`fx`)로 `fsync` 기록**한 뒤 `Step`에 투입합니다(`Step`은 `RunModeOnline`과 `RunModeForensicReplay` 양쪽 동일하게 비공개 `setMarkAndFX`만 적용하며 `MarketCausalHorizon`을 전진시키지 않고 `OnFact`/`OnWarmupFact`를 호출하지 않아 다운타임 노후 마크 오탐을 차단하고 `OpenForensic` 0-ULP 동치를 유지; MTM 노후 킬스위치 평가는 Step 3 백필 완료 후 활성화).
       - *비종결 주문 & 오프라인 원장 전수 대사*:
         - **비종결 주문 확정 및 `NotFoundCount`/`WindowElapsed` 기록 규약**: Step 2 진입 시 `WindowElapsed` 평가 전에 거래소 REST(`/info`/서버 시각)로 `EstimatedClockOffset`을 필수 재측정(`|EstimatedClockOffset| > MaxClockDriftMs` [`30s`] 시 `HaltClockDrift` + `AlertSink`)합니다. `reconcile.go`는 `WorkingOrderView`의 `SubmittedAtUs`·`ExpiresAfterMs`를 사용해 `QueryOrder(ctx, QueryOrderReq{InstrumentID, ClientOrderID, VenueOrderID, SubmittedAtUs})`로 조회합니다(KIS는 `SubmittedAtUs`로 주문일 `INQR_STRT_DT`를 복원해 자정 이후 재기동 시에도 전일 주문을 정상 조회). `StateUnknownSubmit`이 `ErrOrderNotFound`를 반환하면 `2s` 간격으로 재조회하며, 거래소별 만료 대기창 경과 여부(`OnChainCLOBProtocol`: 서버 시각 도메인 통일 **`estimatedServerMs > wo.ExpiresAfterMs + DefaultClockMarginMs`**; Binance `OrderBookProtocol`: `nowMs > wo.SubmittedAtUs/1000 + recvWindowMs + DefaultClockMarginMs`; KIS: `nowMs > wo.SubmittedAtUs/1000 + httpTimeoutMs + 10_000`)를 `ControlMeta.WindowElapsed`에 명시 기록합니다. 1차 `ErrOrderNotFound`(`NotFoundCount == 0 → 1`) 또는 `WindowElapsed == false` 구간에서는 `WALRecord.state_after = StateUnknownSubmit`을 유지하며 `Step`이 `StateRejected`로 전이하지 않습니다. **`NotFoundCount >= 2 && meta.WindowElapsed == true`** 둘 다 충족할 때에만 `FSMEvQueryNotFound -> StateRejected`를 확정합니다.
         - **거래소별 매칭, 체결 멱등 대사, KIS 수수료·거래세 산출 & 격리 담보 동기화**: Binance는 `newClientOrderId`, Hyperliquid는 128-bit `cloid`로 매칭합니다(`hyperliquid.QueryOrder`는 `unknownOid` 시 `ErrOrderNotFound` 전 `POST /info` `userFillsByTime`(`SubmittedAtUs - DefaultClockMarginMs` 이후) `cloid` 교차 조회 필수). KIS 미귀속 대사는 `QueryUnattributedOrders` 후보에서 **`working_orders ∪ recently_terminal_orders ∪ applied_fill_ids` 기귀속 `VenueOrderID`(`ODNO`)를 먼저 제외**한 뒤 `ClientOrderID == ""`·`InstrumentID`·`Side`·`Qty`(지정가 `LimitPrice` 포함)·`CreatedAtUs ∈ [SubmittedAtUs-10s, SubmittedAtUs+60s]`로 매칭하며, 후보 `>= 2`건이면 `StateUnknownSubmit` + `Halt` + `AlertSink` 에스컬레이션합니다. 체결은 `OrderStatusReport.Fills` 개별 `VenueFillID` 우선(`AppliedFillIDs`), 미제공 폴백만 누적 차액(`deltaQty`, `deltaNotional / deltaQty`, `report.Fee - wo.CumFee`, `report.Tax - wo.CumTax`)·`ReconciledCumFilledQty` 갱신(`StateCanceled`+미반영 `Fills` 시 `FactOrderFill` 선행). **KIS 체결 비용 산출**: KIS `inquire-daily-ccld`가 수수료·거래세를 미제공하므로 `internal/execution/reconcile.go`가 `VenueID == "KRX"` 체결에 대해 누적 체결명목 `(wo.CumFillNotional, fillNotional)`과 활성 `ListingSpec.{TakerFeeBps, SellTaxSchedule}`(`SideSell` 시 `spec.KRXSellTaxBps`, `SideBuy` 시 `0`) 기준 원 단위 내림 누적 차액(`floorWholeKRW(cumNotional, bps) - floorWholeKRW(priorNotional, bps)`)으로 `Fee`·`Tax`를 산출해 `WorkingOrderView.{CumFee, CumTax}`와 `FactOrderFill`에 반영합니다. Hyperliquid `MarginIsolated`는 `clearinghouseState` `IsolatedLocked` 차액을 `isolated_collateral_adjusted` `"LEDGER_EVENT"`(`ApplyIsolatedCollateral`)로 동기화합니다.
         - **다운타임 원장 이벤트 대사 & `CancelRequested` 자동 취소 발송**:
           - *조회 창 & 멱등*: `pruneWatermarkUs = max(state.LedgerPruneWatermarkUs[realm], last_reconciled_ledger_us[realm] - 14d)` 하한과 겹침 룩백 **`lookbackFromUs = max(pruneWatermarkUs, last_reconciled_ledger_us[realm] - lookbackWindow)`**(`24x7` `15m`, `KRX` `24h`)으로 `QueryDowntimeLedgerEvents(ctx, lookbackFromUs, nowUs)` 11종 `"LEDGER_EVENT"`(§6.1 정본, `"liquidation_or_adl"` 포함)를 조회합니다(`AppliedLedgerEventIDs[realm]` 멱등 중복 차단; `fromUs < pruneWatermarkUs` 또는 `AvailUs < pruneWatermarkUs` 거부).
           - *KIS 전용 규약*: KIS는 T+2 결제 이벤트 API가 없고 `inquire-balance`가 매수·매도 모두 T+2 정산(`Cash`=`dnca_tot_amt`, `ProjectedTotal`=`prvs_rcdl_excc_amt`)하므로, 로컬 만기 `PendingSettlement`(`MaturityAvailUs <= nowUs`) 정산 후 사후 잔고가 **`|brokerProjectedTotal[a] - (SettledCash_post[a] + UnsettledCash_post[a])| <= tol` AND `brokerCash[a] >= SettledCash_post[a] - tol`** 둘 다 충족할 때 결정론적 `VenueEventID = "kis:settle:<date>:<asset>"`로 `"settlement_matured"`를 합성합니다(불일치 시 `HaltManual` + `AlertSink`). `EnvLive` 배당·이자·입출금은 기간 내역 TR(`TTTC8001R`/`CTRP6548R` 등, `VenueEventID = "kis:<tr_code>:<date>:<seq>"`)로 수집하고, 미지원 `EnvPaper`(`openapivts`)는 D+2 스냅샷 `"settlement_matured"`만 합성하며 미설명 차액(`> --cash-tolerance`) 시 `HaltManual` + `AlertSink` 정지합니다.
           - *반영 후 취소·리스크 재평가*: 확정 결과를 WAL `fsync` → `Step` 반영 후 `last_reconciled_ledger_us[realm]`을 갱신하며, Phase 2b 다운타임 `"liquidation_or_adl"`은 즉시 `CoordNeutralizing` + `entry_halted = true` 전이합니다. **단일 `OrderStatusReport`의 모든 `Fills`와 종결 이벤트를 `Step`에 반영한 뒤, 여전히 활성인 `State ∈ {StateAcked, StatePartialFill} && CancelRequested == true` 주문에 한해 Step 3 전 `CancelDispatched`를 확정하고, 이어 `PositionRiskRules` 재평가로 `|pos| > maxAbsQty` 잔여 초과분을 대역외 `FactExternalOrderSubmitted(ReduceOnly=true)`로 축소 발송합니다.**
       - *계좌 모드별 브로커 현금·담보·포지션 수량 대사 공식*: 대사 후 전 종목 포지션 수량 `|report.SignedQty - ledger.SignedQty| == 0`을 0-허용오차로 필수 검증(불일치 시 즉시 `HaltManual` + `AlertSink`)합니다. 현금·담보는 CLI `--cash-tolerance`(`tol`, 기본 `0`) 기준으로 (a) `MarginCashOnly` 중 `AccountBalanceReport.ProjectedTotal` 제공 거래소(KIS `SettlementT2`: `Cash`=`dnca_tot_amt`, `ProjectedTotal`=`prvs_rcdl_excc_amt`)는 **`|brokerProjectedTotal[a] - (SettledCash[a] + UnsettledCash[a])| <= tol` AND `brokerCash[a] >= SettledCash[a] - tol`**(T+0/T+1 미결제 매수대금 포함 `dnca_tot_amt` 오탐 차단), `ProjectedTotal` 미제공 `T+0` 현물은 `|brokerCash[a] - SettledCash[a]| <= tol`(및 `Unsettled` 제공 시 `|brokerUnsettled[a] - UnsettledCash[a]| <= tol`), (b) `MarginCross`는 `|brokerCash[a] - (SettledCash[a] + Σ_{cross_perp} LockedCollateral[a])| <= tol`(Hyperliquid `QueryAccountState`는 `Cash["USDC"] = crossMarginSummary.accountValue - Σ_cross unrealizedPnl`로 변환), (c) `MarginIsolated`는 `|brokerCash[a] - SettledCash[a]| <= tol` 및 포지션별 `|report.IsolatedLocked - ledger.IsolatedLocked| <= tol`(Hyperliquid HIP-3 `marginUsed`)로 확정하며, 어느 하나라도 위반 시 `Halt` + `AlertSink`로 정지합니다(허용치 이내 미세 차이는 경보 로그만 기록하고 원장 무음 변경 금지).
       - 대사 결과 미해결 `StateUnknownSubmit`/`StateUnknownCancel` 주문이 `0`건이 되면 Step 2가 승격한 **`HaltReconcileUnknown` 비트가 설정된 경우에 한해** `RiskControlEvent(ControlSource=ControlSourceReconcile, ReasonCode="halt_cleared")`를 통합 WAL에 `fsync` 기록합니다. `Step`은 `ControlSource == ControlSourceReconcile`에 대해 오직 `HaltReconcileUnknown`만 해제하므로 `HaltDailyLoss`/`HaltLiquidation`/`HaltCapitalCap`/`HaltCoordEscalated`/`HaltManual`/`HaltClockDrift` 영구 래치는 자동 재기동으로 우회 해제되지 않습니다. 영구 래치 해제는 운영자의 `--reset-halt=true`(`ControlSource == ControlSourceOperator`) 또는 `daily_rollover`(`HaltDailyLoss` 한정)만 허용하며, 미해결 미확정 주문이 남아 있으면 `HaltReconcileUnknown`을 유지합니다.
    3. **Step 3 (공백 구간 `Warmup` 백필 — `G2` 포렌식 동치)**: Step 1→2 완료 직후 주문 게이트 개방 전 `RiskControlEvent(ControlSourceWarmup, "warmup_start")`를 WAL 기록합니다. **활성 구독 유니버스(비구독·비보유·상폐 제외)** × 필요 `FactKind`별 워터마크 `wm = last_fact_avail_us_by_instrument[id][kind]`(`FactWatermark{LastAvailUs, SeenDiscriminators}`)로부터 `fromByInstrumentKind[id][kind] = max(wm.LastAvailUs, now - maxStrategyWarmupLookback)`으로 `FeedEventSource.BackfillRange(ctx, fromByInstrumentKind, now)`를 호출합니다. 반환 `[]FeedEvent`는 WAL 기록·`Step` 투입 전 **§2.2 정본 키 `(SourceAvailable, FactKindPriority, SourceEvent, CanonicalInstrumentID, FactDiscriminator)` 오름차순 안정 정렬**합니다. `f.SourceAvailable < wm.LastAvailUs || (f.SourceAvailable == wm.LastAvailUs && slices.Contains(wm.SeenDiscriminators, disc))`인 기처리 팩트만 스킵하고 미처리 팩트만 `f.WithWarmup()`(`FactFlagWarmup`) `"FACT"`로 WAL 기록·`Step` 투입합니다(`OnWarmupFact`만 호출, `Intent`·`WorkingOrders`·비-주문 원장 정산 억제, `last_marks`/`last_fx` 과거 덮어쓰기 금지). `strategy.Ready() == true` 및 온라인 피드 동기화 완료 시 `RiskControlEvent(ControlSourceWarmup, "warmup_end")` `fsync` 후 주문 게이트와 MTM 킬스위치를 개방합니다.
- **정상 종료(`SIGINT`/`SIGTERM`) 및 3단계 크래시 안전 컴팩션(`C0`→`C1`→`C2`)**:
  - *정상 종료*: `SIGINT`/`SIGTERM` 시 리듀서 세이프포인트에서 신규 진입 중단 → 후미 `"FACT"` `Flush + fsync` → `realm.sock` 닫기 → `realm.lock`(그룹 시 `coordinator.lock` 포함) 해제.
  - *컴팩션 트리거·보존*: `>= 10,000` WAL 레코드·`>= 64 MiB`(볼륨 트리거 최소 간격 `>= 5m`) 또는 `24h`(`last_wal_seq > wal.base_seq` 신규 레코드 `>= 1`건 시만 실행, 주말 빈 덮어쓰기 차단) 도달 시 리듀서 세이프포인트에서 동기 실행(정지 `<= 200ms`, Phase 2a 검증). 회전 세그먼트 `retention_days`(기본 `30d`) 경과분은 gzip 아카이브·정리하되 가장 오래된 보관 세그먼트의 기준 `snapshot.<base_seq>.json`은 함께 보존.
  - **C0**: `RiskControlEvent(reason_code="compaction_prune", LedgerPruneWatermarkUs)` WAL 기록·`Flush + fsync` 후 `Step(st, compactionPruneFact)` 적용(`LastIngestSeq`·`RollingHash` 동기화, `OpenForensic` 0-ULP).
  - **C1**: 비공개 `pruneHistory`가 `last_avail_us` 기준으로 (a) `recently_terminal_orders` `TerminalAtUs >= last_avail_us - 14d`, (b) `applied_fill_ids` `WorkingOrders ∪ RecentlyTerminalOrders` 및 `TerminalAtUs >= last_avail_us - 14d`(KRX 주말·추석/설 연휴 T+2 결제 주기 및 KIS 기귀속 `ODNO` 제외 필터 보장), (c) `applied_ledger_event_ids[r]` `availUs >= LedgerPruneWatermarkUs[r]`(`max(prev, last_reconciled_ledger_us[r] - 14d)`)만 보존. 전체 스냅샷(`snapshot_wal_seq`, `interned_instruments`, `last_fact_avail_us_by_instrument`, `pending_dispatch_queue`, `decision_seq`, `external_order_seq`, `last_avail_us`, 원장·주문·전략·Coordinator)을 `forward.WriteFileAtomic(path, data, 0o600, 0o700)`으로 `snapshot.json`(및 필요 시 `snapshot.<snapshot_wal_seq>.json`)에 원자 교체.
  - **C2**: (C2a) 활성 WAL을 **`realm.%020d.jsonl`**(그룹 **`group.%020d.jsonl`**)로 `rename(2)` + `forward.SyncDir(walDir)`, (C2b) `base_seq = snapshot_wal_seq` 새 활성 WAL `WriteFileAtomic` 생성. C1~C2a 크래시는 `wal_seq <= snapshot_wal_seq` 멱등 스킵, C2a~C2b 크래시는 Step 1 회전 팁 일치(`wal_seq == snapshot_wal_seq`)로 복구, `wal.base_seq > snapshot_wal_seq`는 fail-closed.
  - 네트워크 I/O는 비동기 워커 분리, 리듀서 입력 큐에 **`RiskHalt`/`CancelAll` 우선 레인**(우선 레인·인바운드 `OrderFill`/`OrderAck`/`OrderCancel` 무차단; 아웃바운드 큐 포화는 `PRE_SUBMIT` 전 `outbound_queue_full` 사전 거부).
- **MTM 킬스위치, 레이트리밋·WS 갭 복구, 피드 워치독 & 비상 청산 CLI**:
  - `AccountBaseCurrency`(미지정 시 `VenueSpec.AccountBaseCurrency`) 환산 **`Equity_now - Equity_rollover - NetExternalCashFlow_today`**(전 실현·미실현 MTM, 펀딩·배당·이자·`FeeExpense`·`TaxExpense`·`BorrowExpense`·`LiquidationAdjustment` 반영)로 일일 손실 킬스위치 감시.
  - **레이트리밋 & WS 갭 복구 (`internal/venue/{kis,binance}`)**: KIS(모의 ~2–5 req/s, 실거래 ~20 req/s)·Binance 환경별 토큰 버킷에 **취소(`CancelOrder`)·킬스위치 전용 우선 버킷** 분리. Binance Spot은 2026-02-20 `listenKey` 종료 대응 서명 WS API(`wss://ws-api.binance.com:443/ws-api/v3` / 테스트넷 `wss://ws-api.testnet.binance.vision/ws-api/v3`) `userDataStream.subscribe`, USD-M Futures는 `listenKey` `30m` 갱신. 양측 모두 WS 재연결 직후 `QueryOpenOrders`+`QueryAccountState` 갭 대사, L2 시퀀스 갭(`U`/`u`) 시 스냅샷 재동기화 전 신규 진입 차단.
  - **피드 워치독 & DMS**: `VenueSpec.MaxFeedSilence`, FX 만료(`MaxFXStalenessDuration`[`24x7`]/`MaxFXStalenessSessions`[`KRX`/`NYSE`]), 직전 `5m` 중앙값 대비 `MaxMarkJumpBps` 이탈 시 fail-closed(신규 진입 차단, `IntentCancel` 허용). KIS·Binance Spot은 로컬 워치독+`TIFIOC`+`AlertSink`; Binance USD-M Futures는 `ScheduleCancelPort` `POST /fapi/v1/countdownCancelAll`; Hyperliquid(Phase 3b)는 `onchain_clob.go`가 `deadlineMs >= estimatedServerMs + 5000ms`·일일 10회 한도로 `PrepareAndSignScheduleCancel(nonce, deadlineMs)` → WAL `RiskControlEvent(reason_code="schedule_cancel_dispatched", Nonce)` `fsync` → `BroadcastSigned`, 발동 후 `QueryOpenOrders` 동기화(미적격·한도 초과 시 로컬 워치독+`AlertSink`).
  - `parangsae emergency-flatten --realm <env>/<venue>/<account> --reduce-only [--hedge-group-config <file>]`:
    - `cmd/parangsae/emergency_flatten.go`는 `net`/`syscall.Flock` 비호출, `PortFactory`·`AlertSink` 주입 후 `internal/execution.RunEmergencyFlatten` 위임.
    - 온라인 데몬 응답 시 `realm.sock`(`local_ipc` `"unix"`, UID 검증)으로 전달하며 TOCTOU(Time-Of-Check to Time-Of-Use) 차단을 위해 4단계 실행: (1) 인플라이트 신규 워커 context 취소·드레인(`OnChainCLOBProtocol`: `estimatedServerMs > maxInflightExpiresAfter + DefaultClockMarginMs`), (2) 거래소 재조회·2차 `CancelAll`, (3) `ReduceOnly` 청산, (4) 포지션 0·미확정 주문 0건 재검증(`OnChainCLOBProtocol` `estimatedServerMs > maxInflightExpiresAfter + DefaultClockMarginMs && NotFoundCount >= 2`, `OrderBookProtocol` 만료창[`recvWindow + DefaultClockMarginMs`/KIS `httpTimeout + 10s`] `&& NotFoundCount >= 2` 미충족 시 종료코드 `1` + `AlertSink`). `--hedge-group-config` 실행 중 임의 멤버 호출 시 그룹 전체 `entry_halted = true` 래치 및 **전 멤버 레그 유예 `0s` 동시 청산**.
    - **KIS 멀티슬리브(`--sleeves-config`)**: 온·오프라인 모두 합산 주문 금지, `snapshot.json`+WAL 복원 **보유 슬리브별(`SleeveID` UTF-8 오름차순 + `"SYSTEM"`) 독립 `ReduceOnly` 주문** 분할 발송으로 `Σ(Sleeve Subledgers + SYSTEM) == GL Control (0-ULP)`·`ReplayMultiSleeveForensic` 보존.
    - 데몬 중지/무응답 시 `syscall.Kill` 없이 `AcquireFileLock(lockPath, 0o700)`(`LOCK_EX|LOCK_NB`) 획득으로 종료 판정 후 5단계 오프라인 청산:
      1. *락*: `hedge_group.ref`(`0600`) 존재 시 `--hedge-group-config` 없는 단독 청산 종료 `2` 거부; 그룹은 `coordinator.lock` → 사전순 전 멤버 `realm.lock`(단독 `realm.lock`) 획득.
      2. *복원(`--force-venue-state` 비상 탈출구)*: 정본 `snapshot.json` 로드 → **`snapshot.interned_instruments`로 `MutableInterner` 선행 복원** → `req.AssetSpecProvider`(Phase 3b `hlmargin.NewProvider()`) + no-op `Strategy`로 `RunModeForensicReplay` 활성 WAL(`wal_seq > snapshot_wal_seq`, torn-tail 절단) 리플레이 → `onchain_clob.go` `max(snapshotNonce, maxReplayedWALNonce)` 복원. WAL 손상 시 `--force-venue-state=true`는 로컬 리플레이 우회 후 거래소 실잔고(`QueryOpenOrders`/`QueryAccountState`) 기준 취소·`ReduceOnly` 청산 + `AlertSink` + `force_venue_flatten.json` 기록.
      3. *인플라이트 승격·대사·만료 대기*: 전 대상 레그 `PortFactory` 생성 → REST `EstimatedClockOffset` 재측정(`|offset| > MaxClockDriftMs` 시 경보) → 인플라이트 주문(`StateDispatching`/`StateSigned`/`StateSubmitted`→`StateUnknownSubmit`, `StateCancelPending`/`StateCancelSigned`→`StateUnknownCancel`) `OrderUnknown` WAL `fsync` 승격 → `OnChainCLOBProtocol` `StateUnknownSubmit` 존재 시 `estimatedServerMs > maxInflightExpiresAfter + DefaultClockMarginMs` 대기 → 주문·포지션·마크/FX 대사 및 `reconcile_mark_snapshot` WAL 기록.
      4. *취소·청산·WAL 기록*: 미체결 취소(`OnChainCLOBProtocol` `PRE_SUBMIT(CancelStage=CancelStageDispatched, ControlMeta.Nonce)` `fsync` 후 `BroadcastSigned`)·`1s` 폴링 확정 → §5.3 `ReduceOnly` 규약으로 **`OrderLimit + TIFIOC`**(`MarkPrice × (1 ± max_slippage_bps/10000)` `TickTable` 양자화, `--timeout` 내 최대 3회·`1s` 간격; KIS 멀티슬리브는 동일 `InstrumentID`를 `SleeveID` 오름차순 직렬화해 선행 `ODNO`/종결 확인 후 발송) 청산 → 단조 `wal_seq`로 `entry_halted = true`(`"COORD"`)·**`FactExternalOrderSubmitted` 단일 `PRE_SUBMIT`**(Hyperliquid `ControlMeta.Nonce` 포함; `OrderDispatched` 중복 금지, `CoordNeutralizing` 동일)·`OrderCancel`·`OrderFill`·`RiskControlEvent` 통합 WAL `fsync`(부분 불통·미체결 시 도달 가능 레그 우선 청산·`AlertSink`·종료 `1`).
      5. *포지션 0 재검증*: 전 대상 레그 미체결 0·`StateUnknown*` 0(만료창 `AND` `NotFoundCount >= 2` 또는 종결)·포지션 0 확인 시에만 종료 `0`(잔존 시 `1`).

#### 6.3 Cross-Realm Risk Coordinator (Phase 2b) & 전 구간 상관관계 봉투

- **Cross-Realm Risk Coordinator (Phase 2b 구현 — [D9](#resolved-design-decisions), Binance 현물+선물 캐리 및 Phase 3b Hyperliquid 공용 단일 멀티-`Realm` 프로세스)**:
  - `parangsae live --hedge-group-config <file> --strategy <cli_key> [--receipt <file>]` 단일 멀티-`Realm` 프로세스(플래그 배타 규칙은 [주요 CLI 검증·배타 규약](#v2-cli-서브커맨드-플래그-및-종료코드-규약) 참조)는 **단일 결정론적 리듀서 코어**(`internal/runtime.Step`, `Accounts map[spec.Realm]*ledger.GLControl`)가 프로세스 인그레스 허브의 단일 단조 `IngestSeq` 스트림을 소비하고, 전 멤버 레그의 시장·주문·체결·Coordinator 상태 전이를 `<realm-root>/<env>/coordinator/<group>/wal/group.wal.jsonl`(+ 회전 `group.%020d.jsonl`) 통합 WAL에 원자 기록한 뒤 각 레그 비동기 워커로 팬아웃합니다. 기동 시 기존 `hedge_group.ref`의 `hedge_group_id`가 불일치하거나 멤버 디렉터리에 비-flat 단독 `wal/realm.wal.jsonl`이 존재하면 종료코드 `2`로 거부하며, 통과 시 각 멤버 `Realm` 디렉터리에 `hedge_group.ref`(`0600`, JSON 스키마 `{"schema_version": 2, "hedge_group_id": "...", "coordinator_dir": "...", "bound_at_utc": "RFC3339"}`)를 기록합니다(`hedge_group.ref`는 비정상 종료·크래시 시 삭제하지 않으며, 전용 CLI `parangsae live --hedge-group-config <file> --dissolve`가 모든 멤버 레그의 거래소 대사상 포지션 0[flat]·비종결/`Unknown` 주문 0건을 확인한 정상 해체 경로에서만 원자 삭제).
  - **락 획득 순서, 단일 원자 배치 `PRE_SUBMIT`, 단일 파일 원자 컴팩션 & 멀티-`Realm` 포렌식 재생**: `coordinator.lock` → 사전순 전 멤버 `realm.lock` 순으로 락을 획득합니다. 다수 레그 `Intent` 배치는 모든 `PRE_SUBMIT`을 `group.wal.jsonl`에 연속 기록 후 1회 `Flush + fsync` 성공 시에만 전송합니다. 컴팩션은 §6.2 3단계로 `<realm-root>/<env>/coordinator/<group>/snapshot.json`을 단일 원자 커밋하며, `"COORD"` 포함 멀티-`Realm` 포렌식 리플레이는 `ReplayMultiRealmForensic(dir string, cfg MultiRealmReplayConfig) (MultiRealmReplayResult, error)`로 0-ULP(`G2`)를 유지합니다.
  - `--hedge-group-config` JSON 스키마(멀티-기초자산 예: `BTC`+`ETH` 캐리 포트폴리오):

    ```json
    {
      "hedge_group_id": "crypto-carry-01",
      "reporting_currency": "USDT",
      "bar_interval": "1h",
      "rollover_rule": { "timezone": "UTC", "hour": 0, "minute": 0 },
      "grace_period_sec": 60,
      "imbalance_grace_sec": 30,
      "max_delta_imbalance_bps": 100,
      "max_unhedged_notional": {"asset": "USDT", "amount": "1000"},
      "max_group_daily_loss": {"asset": "USDT", "amount": "5000"},
      "max_slippage_bps": 50,
      "price_relax_steps": 3,
      "legs": [
        {
          "realm": "live/BINANCE/spot_main",
          "sleeve_id": "carry",
          "instrument_id": "BINANCE:spot:BTCUSDT",
          "hedge_ratio": "1",
          "max_order_notional": {"asset": "USDT", "amount": "20000"}
        },
        {
          "realm": "live/BINANCE/perp_main",
          "sleeve_id": "carry",
          "instrument_id": "BINANCE:perp:BTCUSDT",
          "hedge_ratio": "1",
          "max_order_notional": {"asset": "USDT", "amount": "20000"},
          "min_free_margin": {"asset": "USDT", "amount": "2000"}
        }
      ]
    }
    ```

    위 스키마에서 동일 `BINANCE` `Realm`에 속한 모든 `legs[]`는 단일 `MarketType`(`spot` 또는 `perp`)만 허용하며 혼합 시 종료코드 `2`로 거부합니다. `max_order_notional`과 그룹 합산 `max_group_daily_loss`(그룹 일일 리셋은 `rollover_rule`, 기본 `UTC 00:00`, 롤오버 시점 `ReportingCurrency` 환산 합산 `EquityRollover`를 `coordinator.group_daily_baseline`에 고정 기록하며, 임의 멤버 `Realm`에 `"external_cashflow"`가 반영될 때마다 `Delta × FXRate(Asset -> ReportingCurrency)`를 `coordinator.group_daily_baseline.NetExternalCashFlowToday`에 동시 누적해 입출금으로 인한 그룹 손실 한도 오발동을 차단)는 필수입니다. `min_free_margin`은 마진·파생·공매도 가능 레그에만 필수이고 무레버리지 `MarginCashOnly` 현물 레그는 선택(미지정/`0` 시 비활성)이며, 원시 레그별 `max_daily_loss`는 델타중립 헤지 오발동 방지를 위해 선택·기본 비활성입니다. `hedge_ratio > 0` 가중치와 부호 있는 레그 순수량(`Long > 0`, `Short < 0`)을 `InstrumentSpec.UnderlyingCode`별로 합산해 `net_delta = Σ_i signed_qty_i × hedge_ratio_i`와 `gross_target_qty = max_i |signed_qty_i × hedge_ratio_i|`를 산출합니다. `FeeAsset == Base` 현물 매수 수수료 차감으로 발생하는 미세 수량 오차와 헤지 전량 청산(unwind) 시 남는 거래 불가 dust(`minTradeableDustNotional = max(MinNotional, max_leg(LotStep × markPrice))` 미만)를 처리하기 위해 다음 두 규약을 함께 적용합니다:
    - *전략 주문 수량 사전 보정*: `FeeAsset == Base` 현물+선물 헤지 전략은 Perp 숏 수량을 현물 예상 순수령량(`Qty - Fee`)에 맞추거나 현물 매수 수량을 `targetQty / (1 - feeRate)`로 사전 보정해 구조적 수수료 괴리를 최소화합니다.
    - *`knownBaseFeeDust` 추적 및 불균형 판정*: `knownBaseFeeDust[underlying]`은 해당 `UnderlyingCode` 현물 포지션이 `0` 복귀 시 즉시 `0`으로 리셋하고 부분 청산 시 수량 비례로 차감하며, 상한은 `min(max(LotStep, spotFilledQty × spotTakerFeeBps / 10000), max_unhedged_notional / markPrice_converted)`로 제한합니다. 이종 견적통화(`USDT`/`USDC`) 헤지 비교를 위해 `effectiveDelta = max(0, |net_delta| - knownBaseFeeDust[underlying])`의 명목가치를 `effectiveNotional = effectiveDelta × markPrice × FXRate(quote -> max_unhedged_notional.asset)`(장애 레그 마크 노후 시 정상/중립화 대상 레그의 신선한 `MarkPrice`를 `FXLookup` 환산해 우선 사용; `minTradeableDustNotional` 동일 통화 환산)로 환산한 뒤 아래 조건 중 하나라도 참이면 불균형으로 판정합니다:
      - `effectiveNotional > max_unhedged_notional`
      - `effectiveNotional >= minTradeableDustNotional && gross_target_qty > 0 && effectiveDelta / gross_target_qty > max_delta_imbalance_bps / 10000`
  - **Coordinator 영속 경로, 필수 한도 발동 규약 및 직교 상태 머신**: `--mode=paper`/`--mode=live`를 물리 격리하는 `<realm-root>/<env>/coordinator/<group>/`(`0700`) 아래 다음 3개 파일을 유지합니다:
    - `coordinator.lock`: `AcquireFileLock(path, 0o700)`을 재사용해 파일 권한 `0600`으로 생성합니다.
    - `snapshot.json`: 권한 `0600`으로 전 멤버 스냅샷과 Coordinator 상태를 단일 원자 커밋 정본으로 기록합니다.
    - `wal/group.wal.jsonl`: 권한 `0600`으로 1행 식별 헤더 `{"magic": "PARANGSAE_GROUP_WAL_V2", "schema_version": 2, "env": "...", "hedge_group_id": "...", "base_seq": 0, "strategy_id": "...", "canonical_spec_sha256": "...", "strategy_code_sha256": "..."}`를 기록하며 2행부터 `wal_seq = base_seq + 1`을 부여합니다.
    - *직교 2축 설계 (`entry_halted` 래치 ⊥ 방어적 축소 상태)*: 신규 리스크 진입 차단 래치 **`entry_halted bool`**(`entry_halt_reason`)과 방어적 리스크 축소 상태 `state ∈ {CoordIdle, CoordGuardedWait, CoordDeleveraging, CoordNeutralizing, CoordEscalated}`를 직교 축으로 분리합니다. `entry_halted == true`가 래치된 상태에서도 잔여 오픈 포지션이 존재하면 `CoordDeleveraging`(마진 보호)과 `CoordNeutralizing`(확정 청산/ADL·비대칭 중립화)은 정상 동작하며 완료 후 `CoordIdle`로 복귀하되 `entry_halted == true`는 유지합니다(`entry_halted` 해제 및 `CoordEscalated -> CoordIdle` 복귀는 오직 운영자 `--reset-halt=true` + 전 멤버 레그 거래소 대사 통과 시에만 허용).
    - *`min_free_margin` & `max_group_daily_loss` 발동 규약*:
      - **레그별 `min_free_margin` 미달**: `NG6`에 따라 이종 거래소 마진은 합산되지 않으므로 어느 한 레그의 `FreeMargin < min_free_margin`이 감지되면(`entry_halted` 여부와 무관, `CoordEscalated` 제외) 유예 없이(`0s`) `CoordDeleveraging` 상태로 전이해 양 레그 신규 진입을 차단하고, 델타 중립을 유지하는 **양 레그 동시 비례 `ReduceOnly` 디레버리징**(`OrderLimit + TIFIOC`, 목표 `FreeMargin >= min_free_margin × 1.2` 회복까지)을 실행합니다. 감축 명목은 `deficit = max(0, 1.2 × min_free_margin - FreeMargin)`을 단위 증거금 해제율 `max(1 bps, IMR - takerFee - maxSlippage)`로 나누어 제약 레그 보유 `UnderlyingCode`(UTF-8 오름차순; 단, `ImbalancesByUnderlying[u].State ∈ {CoordNeutralizing, CoordEscalated}`인 기초자산은 중복 축소 차단을 위해 제외하며 보유 전 기초자산이 제외되면 즉시 `CoordEscalated` + `entry_halted = true` + `AlertSink`) 명목 비중에 비례 배분하고 양 레그 수량을 `hedge_ratio` 정렬된 큰 쪽 `LotStep` 배수로 양자화합니다. **전 레그 `FreeMargin >= 1.2×` 회복 AND 전 기초자산 `|net_delta|` 임계치 이내**를 둘 다 충족하면 `CoordIdle`로 복귀합니다(`entry_halted` 기존 값 유지). 만약 제약 레그의 청산 가능 포지션이 전부 `0`(또는 `< minTradeableDustNotional`)에 도달하고 `|net_delta|`가 임계치 이내인데도 `FreeMargin < 1.2 × min_free_margin`이면 무한 재시도 대신 **`CoordIdle` + `entry_halted = true` (`entry_halt_reason = "insufficient_margin_after_full_deleverage"`) + `AlertSink`**(담보 리밸런싱 요청)로 종결합니다. 디레버리징 중 한쪽 레그만 체결되고 반대쪽이 확정 거부·만료되어 비대칭 불균형이 발생하면 `CoordNeutralizing`으로 전이해 잔여 노출을 중립화하며, `max_slippage_bps` 내 미회복 또는 디레버리징 주문 `StateUnknownSubmit` 시 `CoordEscalated` + `entry_halted = true` + `AlertSink` 경보를 래치합니다.
      - **그룹 합산 `max_group_daily_loss` 초과**: `ReportingCurrency` 환산 그룹 일일 순손실이 한도에 도달하면 전 멤버 레그에 `HaltDailyLoss`를 래치하고 미체결 주문을 일괄 취소하며 `entry_halted = true` + `AlertSink` 경보를 발령합니다(잔여 오픈 포지션에 대한 방어적 `CoordDeleveraging`/`CoordNeutralizing`은 계속 활성).
    - *`"COORD"` 페이로드 & 상태 전이*: `CoordinatorSnapshot`과 1:1 정합하는 `{"hedge_group_id": "...", "entry_halted": false, "entry_halt_reason": "", "state": "...", "failing_realm": "...", "grace_deadline_utc_us": 0, "deleverage_relax_step": 0, "group_daily_baseline": {...}, "imbalances_by_underlying": {}, "confirmed_delta_by_underlying": {}, "known_base_fee_dust": {}, "reason": "..."}`를 기록합니다(`CoordDeleveraging` 재시도 완화 단계는 `DeleverageRelaxStep`으로 크래시 경계 보존 및 `CoordIdle` 복귀 시 `0` 리셋; `Realm` 단위 장애는 전역 `state`로 전 그룹 진입을 차단하고, 비대칭 주문 불균형 상태와 유예 타이머는 `imbalances_by_underlying[underlying]`으로 기초자산별 분리):
      - `CoordIdle -> CoordGuardedWait` (일반 장애·미체결 지연 유예 진입)
      - `CoordIdle -> CoordDeleveraging` (레그별 `FreeMargin < min_free_margin` `0s` 진입; `entry_halted == true` 시에도 허용)
      - `CoordIdle -> CoordNeutralizing` (부족 레그 종결 `StateRejected`/`StateCanceled` 확정 불균형 또는 확정 강제청산/ADL `0s` 진입; `entry_halted == true` 시에도 허용)
      - `CoordDeleveraging -> {CoordIdle [전 레그 FreeMargin >= 1.2× 회복 AND 전 기초자산 |net_delta| 임계치 이내] | CoordNeutralizing [비대칭 IOC 만료·거부 불균형] | CoordEscalated [entry_halted = true]}`
      - `CoordGuardedWait -> {CoordIdle [유예 내 대사·임계 복귀 시] | CoordDeleveraging [유예 중 레그 FreeMargin < min_free_margin 및 장애 레그 비-StateUnknown* 시 장애 레그 유계 REST QueryAccountState로 도달성·신선 마크 확보 후 미체결 선행 취소 및 양 레그 비례 디레버리징; REST 불통·마크 노후 시 즉시 CoordEscalated + entry_halted = true + AlertSink] | CoordNeutralizing | CoordEscalated [entry_halted = true]}`
      - `CoordNeutralizing -> {CoordIdle [중립화 완료, entry_halted = true 래치] | CoordEscalated [entry_halted = true]}`
      - `AnyState -> entry_halted = true` (비상 청산 `emergency-flatten` 또는 `max_group_daily_loss` 발동 시; `CoordEscalated`는 자동 전이·복귀 금지 래치 상태)
      - `{CoordEscalated, entry_halted == true} -> {CoordIdle, entry_halted = false}` (오직 운영자 `--reset-halt=true` + 전 멤버 레그 거래소 대사 통과 시에만 허용)
- **장애·불균형 감지 및 유예 분기**:
  - 한쪽 `Realm`의 `StateUnknown*`/`Halt`/`FeedStale`/강제청산 또는 비대칭 `OrderReject`/`OrderCancel`/미체결 지연으로 불균형 충족 시 해당 범위(전역 장애=전 그룹, 단일 불균형=해당 `UnderlyingCode`)의 신규 리스크 증가 주문을 즉시 차단합니다.
  - 부족 레그의 정상 활성 인플라이트 주문이 `imbalance_grace_sec` 이내 대기 중이면 조기 발동하지 않으나, **종결 `StateRejected`/`StateCanceled` + 보완 활성 주문 0건인 확정 불균형은 유예 `0s`로 즉시 `CoordNeutralizing`에 전이**합니다.
  - 일반 장애는 `grace_period_sec`, 미체결 지연은 `imbalance_grace_sec` 동안 `CoordGuardedWait` 대기 후 유예 내 복귀 시 `CoordIdle`로 복귀합니다. 유예 만료 시 장애 `Realm` REST `QueryAccountState`·`QueryOpenOrders`/`QueryOrder` 대사를 수행해 (1) REST 불통 또는 `StateUnknown*`·미확인 활성 주문 `>= 1`건(`net_delta == 0` 포함)이면 즉시 `CoordEscalated` + `entry_halted = true` + `AlertSink`, (2) 미확정 0건·`net_delta == 0`이면 언와인드 없이 `CoordIdle` + `entry_halted = true` + `AlertSink`, 그 외 실질 불균형은 다음 세 규칙으로 처리합니다:
    - **전 경로 선행 취소·확정 배리어 (이중 체결 반전 방지)**: `CoordIdle`·`CoordGuardedWait` 어느 상태에서든 **`CoordDeleveraging` 또는 `CoordNeutralizing` 진입 전** 영향받는 모든 레그의 관련 활성 `WorkingOrders`를 취소하고 `CancelConfirmed`/`Filled` 종결을 확정한 뒤에만 `ReduceOnly` `OrderLimit + TIFIOC`를 발송합니다(`StateUnknownCancel` 시 즉시 중단 + `CoordEscalated` + `entry_halted = true` + `AlertSink`).
    - **확정 수량 중립화, 재기동 재평가 & Dust 종결**: 대사·선행 취소로 확정된 감소/초과 수량만 반대 레그 `OrderLimit + TIFIOC` + `ReduceOnly`로 중립화합니다(`price_relax_steps == 1`: `max_slippage_bps` 단일, `>= 2`: `[0, max_slippage_bps]` `steps - 1` 등분 순차 시도; 상한 내 미체결 또는 중립화 주문 `StateUnknownSubmit` 시 재전송 금지·`CoordEscalated` + `entry_halted = true` + `AlertSink`). 재기동 Step 2 대사 직후 상태별 재평가:
      - *`CoordNeutralizing`*: 미확정 0건 및 전 기초자산 `|net_delta|` 임계치(또는 dust) 이내 시 `CoordIdle` + `entry_halted = true`; 미해소 시 잔여 `price_relax_steps` 재시도 또는 `CoordEscalated` + `AlertSink`.
      - *`CoordDeleveraging`*: 전 레그 `FreeMargin >= 1.2×` AND 전 기초자산 `|net_delta|` 임계치 이내 시 `CoordIdle`(`entry_halted` 유지); 제약 레그 포지션 `0`(또는 dust) + `|net_delta|` 임계치 이내 시 `CoordIdle` + `entry_halted = true` (`"insufficient_margin_after_full_deleverage"`) + `AlertSink`; 비대칭 불균형 시 `CoordNeutralizing`; 미달 잔존 시 재개(미확정·미회복 시 `CoordEscalated`).
      - *Dust 종결*: 잔여 노출이 `MinNotional`/`LotStep` 미만이면 반복 주문 없이 `CoordIdle` + `entry_halted = true`(`max_unhedged_notional` 초과 시 `CoordEscalated`) + `AlertSink`.
    - **미확정(`StateUnknown*`) 주문**: 자동 중립화 금지 + `CoordEscalated` + `entry_halted = true` + `AlertSink`.
- **전 구간 상관관계 봉투(`CorrelationEnvelope`) & 관측성**: 모든 `WALRecord`, `JournalEntry`, `slog` 이벤트에 불변 `spec.CorrelationEnvelope`을 기록합니다. `internal/runtime`·`internal/ledger`는 `TelemetrySink` 포트로만 방출하고 `internal/execution`은 위험 종결·에스컬레이션을 `AlertSink`로 아웃오브밴드 통지합니다.

### 7. 내장 `Causal[T]` 시그널 레이어 & Allowlist `archcheck`

#### 7.1 내장 `Causal[T]` 시그널 레이어 (`internal/signal`)

- **봉인 생성자 및 `archcheck` 경계**:
  - `internal/timeline`에 `causal_combinator` 전용 공개 봉인 함수 `timeline.SealDerived[T](avail int64, v T) Causal[T]`를 제공합니다. `archcheck`는 `SealDerived` 호출을 `causal_combinator`(`internal/signal`)에만 허용하고, 에러 반환 시 제로값 `timeline.Causal[T]{}` 반환은 `typecheck` 단계의 `*ast.ReturnStmt` 문맥에서 `len(ret.Results) >= 2`이고 마지막 결과가 **컴파일 타임 non-nil이 보장되는 에러 표현식**(`errors.New(...)`, `fmt.Errorf(...)`, 또는 패키지 레벨 `var Err* = errors.New(...)` 센티넬; 임의 지역 변수 `var err error`는 `nil` 유출 방지를 위해 불허)인 경우에만 `causal_combinator` 모듈에 한정 허용합니다(`checkReturnStmt`가 조건 충족 `*ast.CompositeLit` 포인터를 `typeCheckCtx.allowedCausalZeroLits map[*ast.CompositeLit]bool`에 기록하고 `composite_checks.go:walkCompositeLit`이 해당 집합 노드를 스킵; 문맥 없는 기존 `boundaries.go:checkFileAST` `CompositeLit` 중복 AST 체크는 `typecheck`으로 이관).
- **핵심 인터페이스, Phase 1 연산자 9종 수식·조합 & `Snapshot()` 비트-정확성 규약**:
  - 모든 `CausalOperator` 공개 생성자는 `spec.InstrumentInterner` 없이 비-float 설정 파라미터(`int`, `fixed.Bps`, `fixed.SignedBps`, `fixed.Int128`, `time.Duration`, 업스트림 `CausalOperator`)만 받아 데이터셋 `manifest.json` 로드 이전 및 `no_float` 모듈(`cmd`)·루트 파사드(`package parangsae`) 어디서나 생성할 수 있게 합니다.
  - *인터페이스 & `QuantizedVector`*:
    - `Step(ev timeline.Causal[timeline.Fact], interner spec.InstrumentInterner) error`(`Strategy.OnFact`에서는 `PortfolioView`, `facade_signal.go`에서는 `CausalFact.interner()` 전달) 및 `Ready() bool`을 제공합니다.
    - `QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error)`: 의사결정 시점 `availUs` 기준으로 전 종목 `MaxAge`(`availUs - lastInstrumentFactAvailUs`)를 결정론적 마스킹하며 `Ready() == false` 시 `signal.ErrNotReady`를 반환합니다. 각 연산자는 자신이 실제로 소비하는 `FactKind`의 종목별 최종 갱신 시각만 기록(예: `NewFundingCarry`는 `FactFundingRate`, `NewSMA`는 `FactBar`만 추적해 무관한 고빈도 틱에 의한 노후 시그널 오통과 차단)하고, 하위 횡단면 연산자는 업스트림 연산자의 종목별 최종 갱신 시각을 기준으로 `MaxAge`를 판정합니다.
    - `Snapshot() ([]byte, error)` / `Restore([]byte) error`: 모든 종목별 상태를 정규 `spec.InstrumentID` 키로 직렬화하고 `float64` 누적기·Neumaier 보상항은 IEEE-754 비트-정확 `uint64`(`math.Float64bits`)로 저장하며, `Restore` 후 다음 `Step`에서 `interner.KeyFor`로 밀집 슬라이스를 재매핑합니다.
    - `CanonicalSpec() string`: 정규 UTF-8 키 정렬 JSON(`{"op":"...","params":{...}}`, 업스트림 조합 시 중첩 `src` 포함)을 반환합니다.
    - `QuantizedVector`: 불변 값 래퍼(`Get(id spec.InstrumentID) (fixed.Int128, bool)`, 정렬된 `Keys() []spec.InstrumentID`, 0-할당 반복자 `Range(fn func(key uint32, id spec.InstrumentID, val fixed.Int128) bool)`)로 `cmd`가 `float64`·힙 할당 없이 결과를 읽게 합니다.
  - *Phase 1 공개 생성자 9종 (시계열 리프 4종 + 레짐 1종 + 업스트림 조합 횡단면 4종 — 모두 **`(CausalOperator, error)`** 반환, 비정상 인자 [`window <= 0`, `periodsPerYear <= 0`, `maxAge <= 0`, `src == nil`, `limitBps >= 5000`, `TargetVolBps == 0`, `MinDwellDays < 0`] 시 `signal.ErrInvalidConfig` 반환)*:
    - 시계열 리프(원시 `Bar.Close` / `FundingRate.Rate` 소비) 4종을 제공합니다: `NewSMA(window int)`(`Bar.Close` 단순이동평균, 종목별 `window` 바 수신 후 `Ready()`), `NewEMA(window int)`(지수이동평균, $\alpha = 2/(N+1)$, 최초 `window`-바 SMA로 시드, `window` 바 후 `Ready()`), `NewVol(window, periodsPerYear int)`(단순 수익률 $C_t/C_{t-1}-1$의 Welford/Neumaier 표본표준편차 `ddof = 1` × $\sqrt{\text{periodsPerYear}}$, `window+1` 바 후 `Ready()`), `NewFundingCarry(window, periodsPerYear int, maxAge time.Duration)`(최근 `window`건 `FundingRate.Rate × periodsPerYear` 평균 [`Rate > 0` = 롱 지급·숏 수취], `maxAge` 신선도 마스크, `window`건 후 `Ready()`).
    - 횡단면·변환(업스트림 `src CausalOperator`를 래핑해 `Step`을 위임하고 `src`의 최신 종목별 float 벡터에 PIT `UniverseStatus` + `maxAge` 마스크 적용) 4종을 제공합니다: `NewCSRank(src CausalOperator, maxAge time.Duration)`(`1e-12` 동률 구간에 평균 순위 midrank를 부여해 `rank / (N - 1)`로 `[0, 1]` 정규화, 유효 종목 `>= 2` 시 `Ready()`), `NewCSZScore(src CausalOperator, maxAge time.Duration)`(Welford/Neumaier 횡단면 z-점수, `std == 0` 시 `0`), `NewWinsorize(src CausalOperator, limitBps fixed.Bps, maxAge time.Duration)`(R-7 선형 보간 분위수 `idx = p × (N - 1)`로 상하위 `p = limitBps/10000` 클립), `NewVolTargetWeights(src, volOp CausalOperator, cfg VolTargetConfig)`(`VolTargetConfig{TargetVolBps, MaxWeightBps, MaxGrossBps fixed.SignedBps; MaxAge time.Duration}` — 생성자에서 비음수 `>= 0` 및 `TargetVolBps > 0` 검증, 현물+선물 캐리 `MaxGrossBps = 20000` [2.0×] 등 `> 100%` 총노출 지원, 비정규화 원시 역변동성 가중 `w_i = (src_i / vol_i) × (TargetVolBps / 10000)` 산출 → 종목별 `±MaxWeightBps/10000` 클립 → `Σ |w_i| > MaxGrossBps/10000`이면 전 종목 비례 축소, `vol_i == 0` 마스킹).
    - 4-축 레짐(`NewRegime4Axis(cfg Regime4AxisConfig)`): `EquityID` 필수(제로 ID·`p00 == 1 && p11 == 1`·`len(FundingIDs) > 0 && FundingPeriodsPerYear <= 0`·윈도 파라미터[`HamiltonBaselineWindow`, `RVShortWindow`, `RVLongWindow`, `ERShortWindow`, `ERLongWindow`, `DrawdownWindow`, `CorrWindow`] `<= 0`·`HamiltonSigmaFloorBps > HamiltonSigmaCeilingBps` 시 `ErrInvalidConfig`), `BondID`·`BTCID`·`FundingIDs`·`VIXSeries`·`VIX3MSeries` 선택으로 4축과 `MinDwellDays`(`== 0` 시 `1` 클램프, `< 0`은 `ErrInvalidConfig`; 최초 원시 상태 `!initialized`는 즉시 `committed = raw` 확정, 원복 시 카운터 `0` 리셋·타 상태 전환 시 `1` 재시작) 히스테리시스를 구현합니다. **스트리밍 정렬**: `EquityID` 바 수신 시점마다 최신 관측 `BondID`·`BTCID` 종가와 `VIXSeries`·`VIX3MSeries` 값을 샘플링해 정렬 수익률을 산출하고 Hamilton·히스테리시스를 1스텝 전진시킵니다(미충족 윈도 `closes <= 20` 시 `ret20 = 0`, `ret60`/`ret120`/`RVLongWindow`/`CorrWindow`는 `0`, `volRatio = 1.0` 폴백). `Ready() == true`는 `EquityID`가 `>= max(2, RVShortWindow+1, ERShortWindow+1)` 바를 수신한 시점이며, 스칼라 출력은 합성 키 `spec.InstrumentID{VenueID: "REGIME", MarketType: "regime", NativeSymbol: "VOL"|"TREND"|"CORR"|"CARRY"|"CRISIS_PROB"}`로 저장합니다(이산 축 `0×Scale`·`1×Scale`·`2×Scale`, `CRISIS_PROB` `[0, Scale]`):
      - `VOL` & `CRISIS_PROB`: 2-상태 Hamilton 필터(초기 사전확률 `alphaHigh_0 = (1-p00)/((1-p00)+(1-p11))`, 최근 `HamiltonBaselineWindow` 수익률 MAD `med(|r|)/0.67448975` `[Floor, Ceiling]` 클램프 [`< 20`건 시 `InitialSigma`], `sigma0 = max(1e-12, base*lowMult)`, `sigma1 = max(1e-12, base*highMult)`, `max(pPred, 1e-15)` 평균 0 가우시안 베이즈 갱신 → `hamProb`), `volRatio = (rvLong > 1e-9 && rvShort > 0 ? rvShort/rvLong : 1.0)`, `VIXSeries`/`VIX3MSeries` 최신값(`vix`, `vix3m`; 미관측 시 `vix = 0, vixSlope = 0.90`, 양수 시 `vixSlope = vix/vix3m`). `sHam = clamp01(hamProb)`, `sVix = (vix > 0 ? clamp01((vix-16)/20) : 0)`, `sSlope = clamp01((vixSlope-0.88)/0.22)`, `sRatio = clamp01((volRatio-0.90)/0.85)`, `crisisProb = clamp01(0.35*sHam + 0.25*sVix + 0.25*sSlope + 0.15*sRatio)`. `VOL`: `2`(Crisis) = `crisisProb >= 0.60 || (vix >= 28 && vixSlope >= 1.00) || (vixSlope >= 1.04 && hamProb >= 0.70)`; `1`(Elevated) = `crisisProb >= 0.30 || vix >= 20 || volRatio >= 1.25 || hamProb >= 0.50`; 그 외 `0`(Calm).
      - `TREND`: Kaufman 효율비(`ERShortWindow`, `ERLongWindow`), `ret20`/`ret60`/`ret120`(`posCount`/`negCount`), `DrawdownWindow` 낙폭 `dd`. `2`(TrendDown) = `(negCount >= 2 && (dd <= -0.08 || (erShort >= 0.25 && ret20 < -0.02) || (erLong >= 0.20 && ret60 < -0.04))) || (dd <= -0.15 && ret60 < 0)`; `0`(TrendUp) = `posCount >= 2 && (erShort >= 0.25 || erLong >= 0.20) && dd > -0.08 && ret60 > 0.01`; 그 외 `1`(ChopMR).
      - `CORR`: `CorrWindow` 롤링 수익률 상관 `corrEqBond`(`BondID` 미지정·부족 시 `0`), `corrEqBTC`(`BTCID` 미지정·부족 시 `0`). `2`(InflationShock) = `corrEqBond > InflationCorrBps/10000`; `1`(RiskOffConvergence) = `corrEqBTC > RiskOffBTCStockBps/10000`; 그 외 `0`(Diversified).
      - `CARRY`: `FundingIDs` 각 종목의 타임스탬프 룩백 구간 `[availUs - 7d, availUs]`·`[availUs - 30d, availUs]` 평균 `rate × FundingPeriodsPerYear`를 관측 종목 간 동일가중 평균해 `f7APR`·`f30APR` 산출(7일 공백·30일 존재 시 `f7APR = f30APR`). `len(FundingIDs) == 0`이거나 30일 관측 0건(`!hasCarry`, `CarryUnavailable`)이면 `QuantizedVector`에서 `"CARRY"` 키를 생략합니다. 그 외 `blended = 0.5*f7APR + 0.5*f30APR`: `0`(Compressed) = `f7APR < 0 || blended < CarryNeutralFloorAPRBps/10000`; `2`(Rich) = `blended >= CarryRichAPRBps/10000`; 그 외 `1`(Neutral).

      ```go
      type Regime4AxisConfig struct {
          MinDwellDays             int
          HamiltonP00Bps           fixed.Bps
          HamiltonP11Bps           fixed.Bps
          HamiltonLowSigmaMultBps  fixed.SignedBps // >= 0 검증
          HamiltonHighSigmaMultBps fixed.SignedBps // >= 0 검증(기본 2.40 = 24000 bps 지원)
          HamiltonInitialSigmaBps  fixed.Bps
          HamiltonSigmaFloorBps    fixed.Bps
          HamiltonSigmaCeilingBps  fixed.Bps
          HamiltonBaselineWindow   int
          RVShortWindow            int
          RVLongWindow             int
          ERShortWindow            int
          ERLongWindow             int
          DrawdownWindow           int
          CorrWindow               int
          InflationCorrBps         fixed.SignedBps
          RiskOffBTCStockBps       fixed.SignedBps
          CarryRichAPRBps          fixed.SignedBps
          CarryNeutralFloorAPRBps  fixed.SignedBps
          EquityID                 spec.InstrumentID
          BondID                   spec.InstrumentID
          BTCID                    spec.InstrumentID
          FundingIDs               []spec.InstrumentID
          FundingPeriodsPerYear    int    // len(FundingIDs) > 0 시 > 0 필수(예: Binance 8h 1095, Hyperliquid 1h 8760)
          VIXSeries                string // 선택: FactSeries VIX 시계열명(미지정 시 vix=0 폴백)
          VIX3MSeries              string // 선택: FactSeries VIX3M 시계열명(미지정 시 vixSlope=0.90 폴백)
      }
      ```

- **수치 안정성·FMA 편차 완화·워밍업**:
  - `arm64`/`amd64` FMA(`FMADD`) 편차 억제·동률 경계 완화를 위해 내적·분산에 명시적 `float64(a*b) + c`와 `CSRank` epsilon(`1e-12`)을 적용(PR 1b CI `ubuntu-latest` + `macos-latest` `go test -count=1 ./internal/signal` 검증).
  - 온라인 평균·분산은 Welford/Neumaier 보정 사용; 보합/거래정지(`std == 0`)는 중립 `0`/마스킹, `NaN`/`Inf` 입력만 `signal.ErrNonFiniteInput` 반환. `EnvPaper`/`EnvLive` 기동·단절 후 워밍업 백필하며 `Ready() == false` 동안 신규 진입 차단.
  - 횡단면 연산자는 `DecisionTime` PIT `UniverseStatus`(`UniverseListed`/`UniverseHalted`/`UniverseDelisted`)·`MaxAge` 마스크 적용 후 정렬 `InstrumentID` 순 축약(`UniverseStatus` 미포함 데이터셋은 기본 `Listed`, 명시 `UniverseStatus`·`FactFlagBarHalted`/`FactFlagBarDelisted` 수신 시 엄격 마스킹). `NewVolTargetWeights(src, volOp, cfg)` 등 다중 업스트림 조합은 동일 인스턴스 공유(`src == volOp`) 시 `ErrInvalidConfig` 거부, 각 `Step`은 `(AvailUs, SourceEvent, InstrumentKey, Kind, IngestSeq, FactDiscriminator)` 완전 키 중복만 멱등 스킵.

#### 7.2 Allowlist `archcheck` 강화 (`internal/archcheck` + `spec/arch/policy.json`)

- **`policy.json` `v2` 스키마 및 권한/규칙명 매핑**: `modules`(루트 `"."`, `cmd`, `examples`, `benchmarks`, 형제 패키지 `internal/tokenizedspec`·`internal/hlmargin`, 3-세그먼트 리프 5개 포함), `float_allowed`, `allowed_dependencies`, `allowed_effects`, `allowed_capability_callers`(`holdout_mint`, `holdout_read`, `causal_combinator`, `fact_seal`[`["internal/runtime"]` 전용 `timeline.SealFact`], `parquet_io`, `read_rpc_post`, `local_ipc`, `tx_sign`), `allowed_ext_modules` (`[]string`, `go.mod` 직접+핀닝 전이 허용 목록), `allowed_ext_importers` (`map[string][]string`, 프로덕션 `u.allFiles` 기준 리프 모듈별 직접 임포트 허용 외부 모듈 접두사 매핑), `no_clock_wall_modules`를 선언하고 `policy.go`·`boundaries.go`·`effects_tables.go`·`typecheck_ctx.go`·`uses_checks.go`·`call_checks.go`·`flow_checks.go`·`alloc_checks.go`·`composite_checks.go`를 동기 갱신합니다.
  - *`typeCheckCtx` 권한 불리언 매핑*: `allowNetRead = allowMarketNet || allowExecNet`(Phase 0–PR 1a 병존 기간 `|| allowLegacyNet`), `allowNetWrite = allowExecNet`(Phase 0–PR 1a 병존 기간 `|| allowLegacyLiveSubmit`), `allowReadRPCPost`, `allowLocalIPC`, `allowTxSign`, `allowFactSeal`.
  - *PR 1b `Violation.Rule` 문자열 & `holdout_mint`/`holdout_read` 판별 규칙*: Phase 0–PR 1a는 기존 `"effect_net"`·`"cap_live_order_submit"`을 유지하다 PR 1b에서 `"net"`·`"live_order_submit"`을 제거하면서 `"effect_market_net"`(`!allowNetRead` 일반 네트워크), `"effect_exec_net"`(`!allowNetWrite` 쓰기 POST/원시 다이얼러 — `allowReadRPCPost`/`allowLocalIPC` 예외 제외), `"cap_local_ipc"`, `"cap_tx_sign"`, `"cap_holdout_mint"`, `"cap_holdout_read"`, `"cap_causal_combinator"`, `"cap_fact_seal"`로 고정하고 `archcheck_test.go` 단언을 동기 갱신합니다. PR 1b의 `matchers.go`/`typecheck_matchers.go`/`uses_checks.go`/`typecheck_ctx.go`는 (a) `!c.allowHoldoutMint`에서 `isPkgScopeObj(obj, forwardPkgPath, "NewHoldoutUnlockToken")`을 `"cap_holdout_mint"`로 차단하고, (b) `!c.allowHoldoutRead`에서 `forward.HoldoutUnlockToken` 타입 참조·할당·인터페이스 흐름·타입 단언뿐 아니라 `info.Selections`/`info.Uses`에서 리시버가 인터페이스 `forward.FactIteratorFactory` 또는 `internal/storage/parquet` 내부 타입인 메서드명 `"OpenHoldout"` 선택/참조를 `"cap_holdout_read"`로 차단합니다(단, `forward.FactIteratorFactory` 인터페이스 값 자체의 보유·전달은 허용).
- **의존성 허용목록, 내부/외부 검사 경계([D7](#resolved-design-decisions)) & 전이 네트워크 전파**:
  - *허용목록 & 리프 격리*: `extdeps.go`와 `extdeps_resolve.go:checkExternalFileImports`(전이 외부 파일 임포트 검사 포함 — `vendor/`·중첩 `go.mod` 우회 차단) 모두 명시적 `allowed_ext_modules` + `allowed_ext_importers` 허용목록으로 전환합니다. `forbid_unsafe`·`forbid_reflect`·`.s` 금지는 **저장소 내부 코드**(first-party)에 적용하고, 핀닝된 외부 모듈(`github.com/coder/websocket v1.8.17`, `github.com/parquet-go/parquet-go v0.24.0` 및 PR 1a PoC 확정 전이 목록[간접 `golang.org/x/sys` 포함 가능], Phase 2a `golang.org/x/sys v0.30.0` direct 승격, Phase 3b `golang.org/x/crypto v0.35.0`·`github.com/decred/dcrd/dcrec/secp256k1/v4 v4.4.0`)은 **`CGO_ENABLED=0` + `os/exec` 금지 + `allowed_ext_importers` 리프 격리**를 검사합니다.
  - *`CgoEnabled = false` 고정*: `extdeps_resolve.go:parseExternalPkgFiles`는 `ctxt := build.Default; ctxt.CgoEnabled = false`를 명시 고정해 `go test -race` 하에서도 `CGO_ENABLED=0` 프로덕션 빌드 그래프를 검증합니다.
  - *`parquet_io` `no_float` 범위*: `no_float.go`는 `parquet_io` 리프에서 외부 `parquet-go` 타입의 **미호출** 인터페이스 메서드·구조체 필드 재귀 검사만 제외하고, first-party 표현식·정의·호출·선택된 메서드 시그니처(`Float()`, `Double()`, `ReadFloats`, `WriteFloats`, `FloatValue` 일체)의 `no_float` 검사는 유지합니다.
  - *`extUsesNet` 소켓 판별*: `internal/archcheck/extdeps_net.go`(`discover.go` 300 LOC 상한 준수 분리)의 `extUsesNet[pkgPath]`는 단순 `import "net"` 유무가 아닌 실제 네트워크 전송·소켓 효과(`net/http`, `crypto/tls`, `net/rpc`, `net/smtp`, `syscall` 소켓, `net.Dial*`/`net.Listen*`/`net.Resolver`/`net.Conn` 심볼)를 판별해 `parquet-go`→`google/uuid/node_net.go`의 읽기 전용 `net.Interfaces()` 오탐을 방지하고 `checkTypes`에서 소비 모듈의 `market_net`/`exec_net` 효과를 검증합니다.
- **네트워크 3분할·로컬 IPC·표준 스트림·루트 파사드 정적 판별 규칙**:
  - `market_net` 전용 모듈에서는 원시 `http.NewRequestWithContext(..., "POST", ...)`를 AST/typecheck로 차단하고, 읽기 전용 `GET`과 봉인된 능력 래퍼 `venuehttp.PostReadRPC` 호출만 정적 허용합니다. 아울러 `internal/venue/venuehttp/{base_url.go,mode_host.go}`는 모든 어댑터(KIS·Binance·Hyperliquid)의 REST(`http`/`https`) 및 WebSocket(`ws`/`wss`) 허용목록 검증 API(`<= 4` 인자 준수)를 제공합니다:

    ```go
    package venuehttp // internal/venue/venuehttp/{base_url.go,mode_host.go,read_rpc.go}

    var (
        ErrEndpointNotAllowed     = errors.New("venuehttp: endpoint not in ReadOrAuthPostEndpointsByEnv")
        ErrEndpointHostNotAllowed = errors.New("venuehttp: endpoint not in AllowedEndpointsByEnv")
        ErrInsecureScheme         = errors.New("venuehttp: insecure scheme requires registered loopback endpoint")
    )

    type ReadRPCRequest struct {
        Registry *spec.Registry // VenueSpec.ReadOrAuthPostEndpointsByEnv[Env] 검증 정본(호출자 자가-허용목록 주입 차단)
        Venue    spec.VenueID
        Env      spec.Env
        Endpoint spec.EndpointSpec // (Scheme, Host[포트 포함 정확 일치], Path) 완전 일치 필수
        Headers  http.Header       // 선택: 추가 요청 헤더(예: KIS appkey/appsecret)
        Body     []byte
    }
    func PostReadRPC(ctx context.Context, client *http.Client, req ReadRPCRequest) (*http.Response, error)
    // base_url.go & mode_host.go: non-ASCII 호스트·userinfo·query·fragment 거부,
    // VenueSpec.AllowedEndpointsByEnv[env]의 (Scheme, Host[포트 포함]) 정확 일치 + Path 접두사 일치 검증.
    // 프로덕션 기본 스킴은 https/wss이며, 단위 테스트 httptest.NewServer(127.0.0.1:<port>)의 http/ws는
    // IsLoopbackHost(u.Hostname()) == true이고 테스트용 spec.NewRegistry에 명시 등록된 경우에만 허용.
    func ParseAllowedEndpoint(reg *spec.Registry, venue spec.VenueID, env spec.Env, rawURL string) (*url.URL, error)
    func RequireAllowedEndpoint(reg *spec.Registry, venue spec.VenueID, env spec.Env, u *url.URL) error
    func URLForLog(raw string) string // 기존 BaseURL/WSURL string 호출부 호환(파싱 실패 시 "[INVALID_URL]")
    func IsLoopbackHost(host string) bool
    func ReadBounded(r io.Reader, maxBytes int64, tooLarge error) ([]byte, error) // opendart·fchart·venue 공용 유계 응답 읽기
    ```

    - `PostReadRPC`는 기본 헤더 `Content-Type: application/json; charset=utf-8`을 설정하고 `req.Registry`의 `VenueSpec.ReadOrAuthPostEndpointsByEnv[req.Env]`와 `req.Endpoint`의 `(Scheme, Host, Path)` 완전 일치(미일치 시 `ErrEndpointNotAllowed` 반환)를 내부에서 직접 검증합니다.
    - `kis.QuoteConfig.BaseURL`은 `url.Parse`로 `(Scheme, Host)`를 추출해 `/oauth2/tokenP`와 결합한 `EndpointSpec`을 생성하며, `QuoteOnlyTransport.Allows(method, path)`는 거래소별 읽기 전용 `GET`(KIS: `GET /uapi/domestic-stock/v1/quotations/...`) 외에 `POST` 요청은 `POST /oauth2/tokenP`(KIS)와 `POST /info`(Hyperliquid)만 허용합니다(단위 테스트는 `spec.NewRegistry`에 `httptest.NewServer`의 `127.0.0.1:<port>`를 등록해 동일 경로 검증).
    - `call_checks.go:recordAllowedNewRequest`는 `read_rpc_post` 모듈(`internal/venue/venuehttp`)에 한해 컴파일 타임 상수 `http.MethodPost` + non-nil body를 허용하되 `checkCallHTTPRequestArgs`·`checkAssignHTTPMutation`·`http.Post`·원시 다이얼러 차단은 유지하며, `venuehttp/transport.go:staysOnServer(u *url.URL, reqHost string)`와 `venue/kis/transport.go:setHeaders(h http.Header, token, trID string)`(`trID`: KIS API 트랜잭션 ID)에서 `*http.Request` 내부 전달을 제거합니다.
  - 주문 전송은 `exec_net`, 트랜잭션 서명은 `tx_sign`(`internal/venue/hyperliquid` 전용)으로 분리합니다. `!c.allowTxSign` 모듈에서는 `crypto/ecdsa`, `crypto/elliptic`, `github.com/decred/dcrd/dcrec/secp256k1/v4`, `golang.org/x/crypto/sha3` 임포트·참조를 `"cap_tx_sign"`으로 차단합니다(`crypto/ed25519`는 영수증 서명·검증용으로 제외; PR 1b `archcheck_test.go`는 비-`tx_sign` 모듈의 `crypto/ecdsa` 심어진 위반으로 즉시 검증).
  - **`no fs_write` 효과 권한 우회(effect bypass) 차단 (PR 1b 활성화 — Phase 0 `legacy (v1)` `internal/broker/kis/token.go` 호환)**: PR 1b에서 `uses_checks.go`가 타 모듈의 `internal/forward.{WriteFileAtomic,RemoveFile,SyncDir,AcquireFileLock,VerifyWritable}` 호출 시 호출자 모듈의 `fs_write` 보유 여부를 검증해 `internal/court`·`"."`·`cmd`·`internal/venue/*`의 파일 쓰기·삭제·락 우회를 차단합니다. 이에 따라 `cmd/parangsae/court_output.go`(기존 `forward.VerifyWritable` [`--receipt-out`/`--dev-report-out`/`--report-html`] 및 `forward.WriteFileAtomic` [`--receipt-out`/`--dev-report-out`])는 `internal/report.{VerifyWritablePath,WriteArtifactFile}`에(`report_cli.go`와 `compare.go`는 기존처럼 `internal/report.{WriteInternalHTMLFile,WriteCompareHTMLFile}` 유지), `cmd/parangsae/{collect_cache.go,collect_fetch.go:saveDARTListFile,collect_bars.go:persistSymbolCorpActions}`는 `internal/ingest/opendart.{WriteCacheFile,RemoveCacheFile}`에, `internal/venue/kis/token.go`는 `internal/secrets.WriteTokenCacheFile`에 위임해 각 도메인 패키지로 책임을 분리합니다(`uses_checks.go`는 `WriteTokenCacheFile` 호출자를 `internal/venue/kis`로 한정해 `no fs_write` 우회를 차단).
  - **`local_ipc` (`realm.sock` 제어 소켓, `internal/execution` 전용)**:
    - *`"net"` 임포트 & 심볼 허용목록*: `boundaries.go`는 `local_ipc` 모듈에 한해 `market_net`/`exec_net` 없이 stdlib `"net"` 단독 임포트(`"net/http"`·`"crypto/tls"` 제외)를 허용하고, `call_checks.go`는 컴파일 타임 `"unix"` 상수 인자 호출(`net.ListenUnix`, `net.DialUnix`, `net.ResolveUnixAddr`) 식별자를 `typeCheckCtx.allowedLocalIPCIdents map[*ast.Ident]bool`에 기록합니다. `uses_checks.go`는 `!allowNetRead` 상태에서 `"net"` 심볼 허용목록(`UnixAddr`, `UnixConn`, `UnixListener`, `ErrClosed`, `allowedLocalIPCIdents` 검증 `ListenUnix`/`DialUnix`/`ResolveUnixAddr`) 외 모든 `"net"` 심볼(`Listen`, `ListenTCP`, `ListenUDP`, `ListenIP`, `ListenPacket`, `ListenConfig`, `Lookup*`, `DefaultResolver`, `Dial*`)을 `"cap_local_ipc"`로 차단합니다(IPC 타임아웃 판별은 `net.Error` 대신 `errors.Is(err, os.ErrDeadlineExceeded)` 사용).
    - *Raw Dial·`SyscallConn`·피어 UID 예외*: `!allowNetWrite`의 `isRawDialCall` 경로(`effects_tables.go:netDialCalls["DialUnix"]`)에서 `c.allowedLocalIPCIdents[ident]`를 예외 허용하고, 0-인자 메서드 `(*net.UnixConn).SyscallConn()`은 `info.Selections`에서 리시버 `UnixConn`·메서드명 `SyscallConn`으로 별도 허용합니다. 피어 UID 검증은 `peercred_linux.go`(stdlib `syscall.GetsockoptUcred`)와 `peercred_darwin.go`(`golang.org/x/sys/unix.GetsockoptXucred`)로 분리하며, `local_ipc` 모듈의 `golang.org/x/sys/unix` 사용은 `{GetsockoptXucred, Xucred, SOL_LOCAL, LOCAL_PEERCRED}`로 한정(`unix.Socket`/`unix.Exec` 차단)하고 `extUsesNet` 전파 예외를 적용합니다.
  - `flow_checks.go`와 호출자(`call_checks.go`, `alloc_checks.go`, `composite_checks.go`, 직접 쓰기 시 `uses_checks.go`)는 `.golangci.yml`의 `argument-limit [4]`를 준수하도록 파라미터 구조체(`interfaceFlowCheck{pos, targetType, argType, expr, sinkDesc}`)로 원본 `ast.Expr`을 전달해 패키지 범위 표준 스트림 `isPkgScopeObj(obj, "os", "Stdout"|"Stderr")` 식별자에 한정한 `effect_fs_write` 예외를 적용합니다. 또한 `emitSingleInterfaceFlow(chk interfaceFlowCheck)`는 모듈 `"."`에서 `chk.targetType`이 명명 인터페이스(제네릭 인스턴스화 포함 `named.Origin()`/`named.Obj()` 기준) `github.com/KimSeogyu/parangsae.Causal` 또는 `github.com/KimSeogyu/parangsae.CausalFact`인 경우만 `causal_sealed` 예외를 허용하며, `any`·타 인터페이스·디코더·`reflect`·타입 단언 및 `timeline.Causal` 제로값 할당은 계속 차단합니다.
- **디렉티브·OS 빌드 태그·파일·주석·비결정성 차단**:
  - `//go:` 허용을 경계 안전 패턴 `^//go:(build|embed)(?:[ \t]|$)`로 제한합니다(`//go:linkname` 및 `//go:noinline` 차단 — `policy_comments.go:{checkZeroComments,checkDocOnlyComments}` 및 `scripts/check_go_comments.py:{scan_go_comments,_tokenize_go}` 4곳 동시 적용, `comments_test.go`의 `scope_b_go_directive_in_doc_allowed`를 `wantOK: false`로 전환합니다). **Phase 0**에서는 `policy_comments.go:scopeBModules`에 `".": true`를 추가하고 `scripts/check_go_comments.py:is_scope_b_path`에 루트 비테스트 `*.go`(`"/" not in rel`) 허용 분기를 추가해 양쪽 패리티를 일치시키며(기존 9개 공개 패키지는 PR 1a까지 양쪽에 유지), **PR 1b**에서 삭제된 9개 공개 패키지를 `policy_comments.go:scopeBModules`(`{".", "examples", "benchmarks"}`)와 `scripts/check_go_comments.py:SCOPE_B_DIRS` 양쪽에서 동시에 제거합니다.
  - **`discover.go` 탐색 확장 및 `allFiles`/`buildFiles` OS 빌드 태그 분리**:
    - *`data/`·`.s` 검출*: `markdown_refs.go`가 참조하는 `isRootOutputDir`의 `data/` 무시 동작을 보존(`TestMarkdownRefsInFrozenAndGeneratedDirectoriesAreIgnored` 호환)하면서 `pkgDiscoverer.walk`에서 저장소 내부 `.s` 검출(Phase 0)과 `data/` 하위 `.go` 검출(PR 1b Item 6 `.parangsae_data/` 이관과 동시 활성화 — `collect --cache-dir`/`--realm-root` `./.parangsae_data/{kr_events,realms}`, `live --cache-dir` `<realm-root>/<env>/<venue>/<account>/dart_docs`, `REALDATA_DEFAULT_DIR` `.parangsae_data/realdata_20261224`)을 수행합니다.
    - *`allFiles` vs `buildFiles`*: `pkgUnit`을 `allFiles`(주석·dot-import·임포트/AST 경계·`allowed_ext_importers` 검사 대상, 모든 OS 파일 포함)와 `buildFiles`(`ctxt := build.Default; ctxt.CgoEnabled = false; ctxt.MatchFile(u.dir, name)` 통과 파일만 `typeCheckUnit`·`typecheck_ctx.go`·`clock_wall.go`에 전달)로 분리합니다.
    - *비-`buildFiles` 크로스-OS AST 가드*: 호스트 OS 불일치로 제외된 OS 빌드 태그 파일(`peercred_darwin.go` 등)의 우회를 막기 위해 `boundaries.go`가 비-`buildFiles` 파일에 대해 AST 수준으로 `local_ipc` `unix.<Ident>` 허용목록(`{GetsockoptXucred, Xucred, SOL_LOCAL, LOCAL_PEERCRED}`), `no_float` 모듈의 `float32`/`float64` 식별자, `no_clock_wall` 모듈의 `time.Now`/`Since`/`Until`/`math/rand`/`math/rand/v2`/`crypto/rand` 호출·임포트를 병행 검사하고 `.github/workflows/ci.yml`에 `ubuntu-latest` + `macos-latest` 크로스-OS `archcheck` 잡을 필수화합니다.
  - `clock_wall.go`는 Tier 0–1 전체(`internal/signal` 포함) 및 **`cmd/parangsae/strategy_*.go` 파일 단위**에서 `time.Now`/`time.Since`/`time.Until`/`math/rand`/`math/rand/v2`/`crypto/rand`와 가변 패키지 전역을 차단하며, `cmd/parangsae/strategy_*.go`에 대해서는 추가로 `os`·`net`·`net/http` 임포트와 `func init()` 선언까지 금지해 전략 파일의 비결정성·외부 I/O 누수를 차단합니다.
  - 허용되는 읽기 전용 패키지 레벨 `var`는 (a) 무부수효과 초기화(`errors.New`, `time.FixedZone`, `timeline.MakeDate`, `fixed.MustBps`, 패키지 로컬 `build*` 테이블 빌더, `event.NewFormLabel`, 상수·컴포짓 리터럴)와 (b) `event.LazyPattern`의 `sync.Once` 불변 정규식 컴파일 캐시로 한정합니다. (a)는 패키지 내 재대입·인덱스 쓰기·`&v`·변경 메서드 호출이 0건이어야 합니다(본문 AST상 리시버 쓰기와 주소 탈출 `&c`가 없는 순수 읽기 전용 포인터 리시버 메서드는 허용하며, 기존 `internal/event/mezzanine/mezzanine.go`의 `newSharesLabel = append(...)`는 PR 1b Item 5에서 패키지 로컬 `buildNewSharesLabel()` 호출로 전환). 컴포짓 리터럴 원소로는 명명 패키지 함수 참조(`*types.Func`)와 위 읽기 전용 규칙을 통과한 동일 패키지 불변 `var` 값 참조(`cmd/parangsae/strategy_monthly_etf.go` `monthlyETFSpecs`의 `multiAssetETFUniverse`/`sectorETFUniverse` 참조 등, `&v`·쓰기 0건)만 허용하고 상태 캡처 위험이 있는 익명 클로저(`*ast.FuncLit`)는 금지합니다(`cmd/parangsae/strategy_registry.go` `strategyRegistryEntries`의 함수형 필드 포함).

### 8. `Court` `v2` & Ed25519 서명 영수증 보안

#### 8.1 `trials.jsonl` 체인, 체크포인트 가드레일, Commit-Before-Peek & 홀드아웃 분할

- **`trials.jsonl` `schema_version: 1`/`2` 공존, 정규 체크포인트 접두사 가드레일, Commit-Before-Peek 2행 스키마 및 `(AssetClass, DateRange)` 홀드아웃 분할**:
  - 이미 커밋된 9행(`schema_version: 1`)의 바이트 접두사를 보존(`scripts/verify.sh trial-log`)하기 위해 `ReadTrialLog`는 행별 JSON 판별자를 적용합니다: `schema_version` 필드가 없거나 `0`인 행은 `schema_version: 1` 디코더로, `schema_version == 2`인 행은 `record_kind` (`"TRIAL"` | `"HOLDOUT_RESULT"`) 분기 후 `DisallowUnknownFields()`로 엄격 파싱합니다.
  - **체크포인트 접두사 가드레일 (`internal/forward/keys/trial_log_checkpoint.json`)**: 빈/초기화 `trials.jsonl`이나 가짜 `go.mod` 오사용 차단을 위해 `.json` 파일 **`internal/forward/keys/trial_log_checkpoint.json`**(PR 1a 초기값: 기커밋 9행 `{"prefix_bytes": 13806, "prefix_sha256": "1c0446942f30a20256ef1ba33bc386e978813472ec3af572cc89345188aa2304"}`)을 `//go:embed` 내장합니다(`.go`가 아니므로 갱신 시 `court_code_version` 불변). `internal/court.CanonicalTrialLog(preregPath string) (court.TrialLog, error)`는 정규 경로 해석·심볼릭 링크 차단만 수행하며, `TrialLogCheckpoint.VerifyFile(path)`는 (1) `court.Judge(ctx, req)` 비-스크래치 정규 로그 기록 직전(`req.TrialLogCheckpoint *forward.TrialLogCheckpoint`, `nil` 시 `forward.DefaultTrialLogCheckpoint()`)과 (2) `ReceiptVerifier.Verify`의 `--trial-log != ""` 교차 대사 시 수행합니다. **`--track=beta_audit`은 정규 `trials.jsonl` 미기록**(`--scratch-trial-log` 명시 시에만 선택 기록), `CountByAssetClass`도 `AUDIT_PASS`/`AUDIT_FAIL` 제외합니다.
  - 신규 행은 기존과 동일한 **2행 Commit-Before-Peek** 규약(`HOLDOUT_UNLOCKED` 사전 기록 → 홀드아웃 실행 → `HoldoutResultV2` 사후 기록 → 성공 시에만 서명 영수증 발급)을 `schema_version: 2`로 계승합니다. 9행(`schema_version: 1`)→10행(`schema_version: 2`) 연결 시 `prev_sha256`는 개행(`\n`)을 제외한 9행 원시 UTF-8 바이트(`bufio.Scanner.Bytes()` 규약)의 SHA-256으로 계산하며, `schema_version: 1` 9행은 `KRX_EQUITY`의 `cumulative_trials_m`($M$)에 `+9`로 합산하되 `dev_sr_annual` 필드가 없으므로 실증 샤프 분산 표본 수 $N$에서는 제외합니다(`schema_version: 2` 표본 5건 미만 시 $c_{\text{HAC}} / T_{\text{eval}}$ 폴백).
  - **`TrialRecordV2` (1행, `dev` 실행 완료 후 기록 — `--unlock-holdout` 시 홀드아웃 실행 직전 기록)** 및 **`HoldoutResultV2` (2행, 판정 확정·`verdict_sha256` 산출 후, 서명 전 기록)** JSON 스키마(`schema_version: 2` Clean Break로 전 구간 `strategy_id` 단일 키 사용; `dev_sr_annual`은 0체결·`std == 0`·런타임 오류 시 `""`로 기록해 $M$에는 합산하되 실증 분산 표본 $N$에서 제외):
    - Row 1 (`TrialRecordV2`):

      ```json
      {
        "schema_version": 2,
        "record_kind": "TRIAL",
        "trial_seq": 10,
        "prev_sha256": "<64-hex>",
        "asset_class": "CRYPTO_SPOT_PERP",
        "hypothesis_id": "H-2026-01",
        "strategy_id": "crypto_funding_carry_v1",
        "selects_by_filings": false,
        "canonical_spec_sha256": "<64-hex>",
        "prereg_sha256": "<64-hex>",
        "dev_manifest_sha256": "<64-hex>",
        "holdout_unlocked": true,
        "holdout_manifest_sha256": "<64-hex>",
        "holdout_start": "2026-01-01",
        "holdout_end": "2026-12-24",
        "instrument_realms": { "BINANCE:spot:BTCUSDT": "backtest/BINANCE/spot" },
        "initial_capital": { "backtest/BINANCE/spot": { "USDT": "100000" } },
        "reporting_currency": "USDT",
        "liquidity_policy": "volume_cap",
        "max_participation_bps": 1000,
        "universe_spec_sha256": "<64-hex>",
        "cost_model": {},
        "court_code_version": "<64-hex>",
        "strategy_code_sha256": "<64-hex>",
        "asset_spec_code_sha256": "",
        "bar_interval": "1h",
        "eval_return_interval": "1d",
        "periods_per_year": "365",
        "dev_sr_annual": "1.85",
        "status": "DEV_PASS | DEV_REFUTED | HOLDOUT_UNLOCKED | UNCOUNTED_PASS | AUDIT_PASS | AUDIT_FAIL",
        "date": "2026-12-24"
      }
      ```

    - Row 2 (`HoldoutResultV2`):

      ```json
      {
        "schema_version": 2,
        "record_kind": "HOLDOUT_RESULT",
        "result_of_seq": 10,
        "prev_sha256": "<64-hex>",
        "unlock_record_sha256": "<64-hex>",
        "verdict_status": "PROVEN_VALID",
        "verdict_sha256": "<64-hex (CanonicalJSONBytes(SignedReceiptV2.payload) SHA-256)>",
        "propositions_passed": ["P1", "P2", "P3", "P4"],
        "cumulative_trials_m": 1,
        "date": "2026-12-24"
      }
      ```

    - `internal/forward/trial_log_v2.go` 공개 타입·시그니처 및 상태 매핑 규약(`internal/forward`는 `no_float`이므로 부동소수점 통계 계산은 `internal/eval`로 분리):
      - `TrialRecordV2.CostModel`의 Go 타입은 `ReceiptCostModel`, `TrialRecordV2.PeriodsPerYear`의 Go 타입은 `string`(`no_float` 준수 10진 문자열 예 `"365"`, `"250.42"`)이며, 공용 로거 API는 `type TrialLog struct { TrialsV1 []TrialRecordV1; TrialsV2 []TrialRecordV2; ResultsV2 []HoldoutResultV2 }` (`forward.TrialLog`, 불투명 파일 핸들 `court.TrialLog`와 별개), `ReadTrialLog(path string) (forward.TrialLog, error)`, `RecordTrialV2(path string, rec TrialRecordV2, canonical bool) (TrialLogAnchor, error)`, `RecordHoldoutResultV2(path string, res HoldoutResultV2) (string, error)`, `CountByAssetClass(log forward.TrialLog, ac spec.AssetClass, maxSeq int) int`(기커밋 `TrialsV1` 행은 모두 `KRX_EQUITY`로 매핑), `ValidDevSRStrings(log forward.TrialLog, ac spec.AssetClass, maxSeq int) []string`(`TrialsV2` 중 `trial_seq <= maxSeq`, `asset_class == ac`, `status ∉ {"AUDIT_PASS","AUDIT_FAIL"}`, `dev_sr_annual != ""` 문자열 목록 추출 — 부동소수점 미사용)로 고정합니다. `internal/court`는 추출된 문자열을 `float64`로 파싱해 `internal/eval.EmpiricalSRVariance(annualSRs []float64) (annualVar float64, sampleN int)`에 전달합니다.
      - 닫힌 상태 매핑은 `TrialRecordV2.status` ∈ `{"DEV_PASS", "DEV_REFUTED", "HOLDOUT_UNLOCKED", "UNCOUNTED_PASS", "AUDIT_PASS", "AUDIT_FAIL"}`, `HoldoutResultV2.verdict_status` ∈ `{"PROVEN_VALID", "REFUTED", "HOLDOUT_NOT_EVALUATED"}`, `ReceiptPayloadV2.verdict_status` ∈ `{"PROVEN_VALID", "DEV_PASS", "UNCOUNTED_PASS", "REFUTED", "AUDIT_PASS", "AUDIT_FAIL"}`로 고정합니다(Row 1 `"DEV_REFUTED"`는 영수증 `verdict_status: "REFUTED"`로 매핑합니다).
      - 오류 중단 규약: `dev` 실행 자체가 런타임 오류로 중단되면 정규·스크래치 `alpha`는 `dev_sr_annual: ""`·`status: "DEV_REFUTED"`로 Row 1을 기록하고, `--track=beta_audit`은 `--scratch-trial-log` 명시 시에만 `status: "AUDIT_FAIL"`로 기록합니다(무로그 `beta_audit`은 미기록). Row 1(`HOLDOUT_UNLOCKED`) `fsync` 이후 홀드아웃 실행 중 I/O 오류·컨텍스트 취소 등으로 판정이 미완료되면 Row 2에 `verdict_status: "HOLDOUT_NOT_EVALUATED"`, `verdict_sha256: ""`, `propositions_passed: []`를 기록해 미종결 잠금을 닫고 영수증을 발급하지 않습니다(`ReceiptVerifier`는 무조건 거부).

  - 홀드아웃 단회성 잠금은 `(AssetClass, DateRange)` 단위의 **기간 교집합**(1일 이상 겹침 거부)으로 분할(`KRX_EQUITY`, `CRYPTO_SPOT_PERP`, `TOKENIZED_EQUITY`; `US_EQUITY`는 `--track=alpha` 홀드아웃 해제 금지)하며, 전역 재사용 차단(`sameHyp`/`samePrereg`/`holdout_manifest_sha256` 중복 시 자산군 무관 거부)을 그대로 유지합니다. `HoldoutStart`/`HoldoutEnd`(`"YYYY-MM-DD"`)의 UTC 마이크로초 경계는 `AssetClass -> Calendar` 매핑(`KRX_EQUITY -> "KRX"`, `US_EQUITY -> "NYSE"`, `CRYPTO_SPOT_PERP -> "24x7"`, `TOKENIZED_EQUITY -> "24x7"`)을 사용해 하한 `lowerBound = cal.DayStartMicros(HoldoutStart)`(이상), 상한 `upperBound = cal.DayStartMicros(HoldoutEnd + 1 calendar day)`(미만)으로 확정하고 `HoldoutStart <= HoldoutEnd`를 강제합니다.

#### 8.2 P1–P4 `v2` 보강, `TrialRequest`/`Verdict` & 다통화 평가 규약

- **다통화 `ReportingCurrency` & `rfEnd`/`RFBenchmark`**: `internal/court.TrialRequest`와 CLI(`--reporting-currency`)에 명시적 평가 기준통화 `ReportingCurrency`를 지정합니다. 다계좌·다통화 포트폴리오의 `EquityCurve`(`timeline.EquityPoint{AvailUs, Equity, RFBenchmark}`)·`netExcess`·P3·`dev_sr_annual`은 스트리밍 `FXRate(t)`(`24x7` `max(MaxFXStalenessDuration, 2 × bar_interval)`, 세션 시장 `MaxFXStalenessSessions` 초과 시 fail-closed)로 `ReportingCurrency`에 환산해 합산합니다. 무위험 벤치마크 `RFBenchmark(t)`는 각 `(realm, asset)` 현금/스테이블코인 초기 자본에 `VenueSpec(realm.VenueID).RiskFreeRateBpsByCurrency[asset]`의 공용 이산 일복리 헬퍼 `ledger.AccrueDailyCompoundFloor`를 적립하고, 비-현금 제3통화 수수료 풀(`BNB`) 초기 예치분은 무이자(`0 bps`)로 유지한 채 모든 자산을 `AccountEquity`와 동일하게 매 `EvalReturnInterval` 경계의 `FXRate(t)`로 `ReportingCurrency`에 시가 환산해 합산합니다(0-ULP `Idle FinalEquity == RFBenchmark(t_end) == rfEnd` 동치 유지 및 수동 환차익·`BNB` 시세 변동의 알파 오분류 상쇄 차단).
- **P1 (Causality)**: 가격·공시·기업행동·매크로 `Series`(`±10%` 충격)에 더해 신규 4종 팩트를 결정론적 시드로 변이(`FundingRate`: 부호 반전 + `×1.5`, `MarkIndex`: `±10%` 충격, `FXRate`: `±5%` 충격, `UniverseStatus`: `Listed ↔ Halted` 토글)하고, 최대 32개 컷오프 중 절반(최대 16개)을 **실제 주문/포지션 변경 직후 시점**에 우선 배정합니다.
- **P2 (Real Fills & Conservation)**: 세션 시장(`KRX`/`NYSE`)은 `ListingSpec.MaxMarkStalenessSessions`(기본 `2` 거래세션), 24/7 크립토·분봉은 `max(ListingSpec.MaxMarkStalenessDuration, 2 × bar_interval)` 기반 신선도를 검증하고, `--track=alpha`에서는 모든 체결 바가 `FactFlagBarVerifiedRaw`를 충족(`AllFillsVerifiedRaw == true`)함을 강제(`--track=beta_audit`은 경고 기록 후 허용)하며, 복식부기 0-ULP 보존과 `len(BankruptRealms) == 0 && LiquidationCount == 0`(멀티-`Realm` 내 단일 계좌 강제청산·파산 누락 차단)을 확인합니다.
- **P3 (Edge Survival — [D10](#resolved-design-decisions))**:
  - *`UnderlyingCode` 초과수익 통합 기여 & `MaxEpisodePnL` 경계*: Top-1 제거는 **O(1) 사후 반사실 차감**으로 확정하며, 개별 `InstrumentID`가 아닌 `InstrumentSpec.UnderlyingCode` 단위 초과수익 항등식(`Σ_u underlyingExcess(u) ≈ netExcess`)을 적용합니다:
    - `underlyingExcess(u) = RealizedNetPnL_u + FundingAndDiv_u + EndOpenMTMPnL_u + NetCashFlowRFInt_u` (`RealizedNetPnL_u = RealizedPnL_u - FeeExpense_u - TaxExpense_trade_u - BorrowExpense_u - LiquidationAdjustment_u`로 오픈·청산 여부와 무관하게 전표 발생 즉시 누적, `FundingAndDiv_u = FundingPnL_u + DividendIncome_u - TaxExpense_div_u`)
    - `episodeExcess(u) = MaxEpisodePnL_u + MaxEpisodeNetCashFlowRFInt_u`
    - `top1 = max(0, max_u underlyingExcess(u), max_u episodeExcess(u))`
    - `remainingExcess = netExcess - top1`, `remainingUnderlyingPnL = (Σ_u underlyingExcess(u)) - top1`
  - *에피소드 경계*: `MaxEpisodePnL`·`MaxEpisodeNetCashFlowRFInt`는 동일 `UnderlyingCode` **전 레그 합산 포지션**이 flat(`∀ leg: qty == 0`)에서 진입해 다시 전 레그 flat 복귀(또는 종료)까지를 1개 에피소드로 정의합니다. 멀티-기초자산(`BTC`+`ETH`) 현물+선물 캐리는 통합 에피소드 순초과수익만 계상(단일 `BTC`는 `underlyingCount >= 2`로 `REFUTED`), 이벤트형 전략(`tender`/`rights`/`buyback_cliff`)은 동일 종목 왕복 에피소드를 독립 추적해 단일 이상치 이익의 후속 손실 상쇄 우회를 차단합니다.
  - *`"FX:..."` 버킷 & 이중 게이트*: `FXTranslation` 손익은 무방향 버킷 **`"FX:<min(FromAsset,ToAsset)>/<max(FromAsset,ToAsset)>"`**(UTF-8 사전순, 예 `"FX:KRW/USD"`)으로 `UnderlyingPnL`에 편입해 `top1` 차감 대상에 포함합니다(전표 순기여 `ToAmount × FXRate(ToAsset -> Reporting, t_end) - FromAmount × FXRate(FromAsset -> Reporting, t_end) - Fee × FXRate(FeeAsset -> Reporting, t_end)` + `NetCashFlowRFInt`; `--track=alpha` 무헤지 투기적 `ApplyFX` 금지). 다양성 **`underlyingCount >= 2`는 비-FX(`!strings.HasPrefix(code, "FX:")`)만 카운트**하며 Top-1 제거 후 **`underlyingCount >= 2` AND `remainingUnderlyingPnL > 0` AND `remainingExcess > 0`** 이중 게이트를 강제합니다.
  - *`NetCashFlowRFInt`, 원통화 누적 & 2배 비용 스트레스*:
    - *`NetCashFlowRFInt`*: 기초자산 `u`의 실제 `freeCash` 변동 `(t_i, ΔfreeCash_i)`에 `VenueSpec.RiskFreeRateBpsByCurrency[nativeAsset]`로 `Σ_i sign(ΔfreeCash_i) × ledger.AccrueDailyCompoundFloor(|ΔfreeCash_i|, rfBps, days(t_i, t_end))`를 합산합니다(매수·담보잠금·수수료·세금·대차비·PIL은 `< 0`, 매도·담보해제·배당·양(+)펀딩·실현이익은 `> 0`; 현물/KRX 공매도 `netShortEncumbrance` 구속 매도/상환 원금은 제외하고 상환 실현손익·비용만 산입).
    - *원통화 누적·최댓값 에피소드*: `RealizedNetPnL`·`FundingAndDiv`·`EndOpenMTMPnL`·`NetCashFlowRFInt`는 `(UnderlyingCode, nativeAsset)` 원통화 누적 후 종료 시점 `FXRate(t_end)`로 일괄 환산합니다. 각 flat-to-flat 에피소드 $e$마다 통화별 `(epPnL_e[asset], epRFInt_e[asset])`를 기록(KRX T+N 매도 유휴이자는 `PendingSettlement.EpisodeID`로 원 에피소드 귀속)하고 종료 시점 단일 최댓값 에피소드 `e* = argmax_e Σ_asset (epPnL_e[asset] + epRFInt_e[asset]) × FXRate(asset -> Reporting, t_end)`로 `MaxEpisodePnL`·`MaxEpisodeNetCashFlowRFInt`를 확정합니다.
    - *수수료 통화 & 2배 스트레스*: Binance Spot `FeeAsset == Base` 수량 차감 수수료는 `PositionInventory = Qty - Fee`로 이미 `RealizedPnL`·`EndOpenMTMPnL`에 반영되어 P3 별도 차감 제외(4배 이중 차감 방지). `BNB`는 `FXRate("BNB/<Reporting>")` 우선·부재 시 신선한 `MarkPrice(BINANCE:spot:BNB<Quote>) × FXRate(<Quote>/<Reporting>)`(미충족 fail-closed). 2배 스트레스는 `ListingSpec.{MakerFeeBps, TakerFeeBps, SlippageBps, NXTSlippageExtraBps, DefaultBorrowFeeBps}` 2배(펀딩비·법정 거래세 `SellTaxSchedule`·배당 원천징수세 `DividendWithholdingTaxBps`는 `1×` 유지).
- **P4 (Epistemic Gate)**:
  - *사전등록 검증*: `internal/court.TrialRequest`에 `PreregPath`를 추가해 `PreregPath`와 `PreregSHA256` 동시 입력 시 불일치를 거부합니다. 정규 `--track=alpha`(비-스크래치) 실행에서는 `CanonicalTrialLog(preregPath)` 위치 확정을 위해 `--prereg`를 필수로 요구합니다(`--prereg` 없이 `--prereg-sha256` 단독 지정은 종료코드 `2` 거부). `--track=alpha --scratch-trial-log` 실행에서는 `--prereg` 또는 `--prereg-sha256` 중 최소 1개를 요구합니다(둘 다 생략하거나 동시 지정 후 해시 불일치 시 종료코드 `2` 거부). `--track=beta_audit`(무로그·`--scratch-trial-log` 모두)은 `--prereg`/`--prereg-sha256` 선택(`""` 허용; 동시 지정 후 불일치만 거부)입니다.
  - *평가 주기, `internal/eval` 공개 계약 & `periods_per_year`*: `internal/eval`은 Tier 0 `internal/{timeline,spec,fixed}`에만 하향 의존(`EVAL --> TL`, `EVAL --> SPEC`, `EVAL --> FIX`; `internal/runtime` 비의존)해 **`ReturnsFromCurve(curve []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) (ReturnsSeries, error)`**(`type ReturnsSeries struct { RawValues, ExcessValues []float64; PeriodsPerYear float64; EffectivePeriods int }`), **`EmpiricalSRVariance(annualSRs []float64) (annualVar float64, sampleN int)`**(표본 분산 `ddof = 1`, `len(annualSRs) < 5` 시 `(0, len)` 반환), **`ComputeHACDSR(ret ReturnsSeries, trialsM int, annualSRVar float64, sampleCountN int) (DSRResult, error)`**(`type DSRResult struct { Sharpe, AnnualSharpe, HACFactor, DSR float64 }`), 및 `float64` 통계 문자열 정규화 함수 **`FormatStatFloat(v float64) (string, error)`**(`!math.IsFinite` 거부, `strconv.FormatFloat(v, 'f', 6, 64)` 후 소수부 말미 `0`/`.` 제거 및 `"-0" -> "0"` 정규화 — `ReceiptMetrics`/`BetaAuditMetrics`/`DevReportV2`/`TrialRecordV2.{PeriodsPerYear,DevSRAnnual}` 단일 포맷터)를 제공합니다. 시리즈 입력 매핑은 `ComputeHACDSR`·`ExcessAnnualSharpe` = `ExcessValues`, `RawAnnualSharpe`·`AnnualVol`·`DevReportRisk.AnnualVolatility`·`TrackingError`·`InformationRatio`·`Beta` = `RawValues`로 1:1 고정합니다. `ReturnsFromCurve`는 `cal.Is24x7() == false`인 세션 시장(`KRX`/`NYSE`)에서 `interval == "1h"`를 에러 거부하고, 세션 `"1d"`는 `cal.TradingDateAt`으로 접은 연속 EOD 세션 간 달력일 합계 `totalCalendarDays`에 대해 **`PeriodsPerYear = 365.25 * float64(len(ExcessValues)) / float64(totalCalendarDays)`**(`len(ExcessValues) == 0 || totalCalendarDays <= 0` 시 에러; KRX ~250, NYSE ~252)로 확정합니다. `cal.Is24x7() == true` 자산군(`CRYPTO_SPOT_PERP`, `TOKENIZED_EQUITY`)은 `"1d"`(`365.0`) 또는 `"1h"`(`8760.0`)를 허용하며, `"1h"` 결측 구간은 0% 수익률을 합성하지 않고 관측된 인접 버킷 간 직접 수익률 `r_k`를 계산합니다.
  - *HAC 보정, 파산 차단, P4 통과 임계값 & `AssetClass` 분산 집계*:
    - *파산 차단 및 비-HAC 샤프 산출*: 임의 평가 시점 `Equity_k <= 0` 또는 `len(BankruptRealms) > 0 || LiquidationCount > 0`이면 즉시 파산(`REFUTED`)으로 fail-closed 판정합니다. 정상 구간 기간별 초과수익률은 스트리밍 `timeline.EquityPoint`로부터 $r_k = (Equity_k / Equity_{k-1} - 1) - (RFBenchmark_k / RFBenchmark_{k-1} - 1)$로 산출하고, 비-HAC 기간별 샤프 추정량 $\widehat{SR}_{\text{eval}} = \bar{r}/s_r$과 **비-HAC 연환산 샤프 `dev_sr_annual = sqrt(PeriodsPerYear) * sr_eval`**(즉 $c_{\text{HAC}}$로 나누지 않은 비-HAC 초과수익률 연환산 샤프; `DSRResult.AnnualSharpe`와 동일 정의로 아래 `srVar_eval` 스케일링과 차원 일치)을 계산합니다.
    - *Lo(2002) HAC 보정 및 DSR $z$-통계량*: 표본 길이 $T = T_{\text{eval}} = \text{EffectivePeriods} = \text{len}(\text{ExcessValues})$에 대해 Lo(2002) Bartlett 가중 자기상관 인자 $c_{\text{HAC}} = \max\!\left(1,\, 1 + 2\sum_{k=1}^{q}\left(1 - \frac{k}{q+1}\right)\hat{\rho}_k\right)$($q = \lfloor 4(T/100)^{2/9} \rfloor$; Newey-West 표준 편향 분모 $T$ 기준 $\hat{\rho}_k = \sum_{t=k}^{T-1}(r_t-\bar r)(r_{t-k}-\bar r) / \sum_{t=0}^{T-1}(r_t-\bar r)^2$, $T < 4$ 또는 $q = 0$ 시 $c_{\text{HAC}} = 1$)를 **Sharpe 추정량 분산에 곱해** 양의 자기상관만 보수적으로 페널티합니다. `ComputeHACDSR`은 표본 왜도 $\hat{\gamma}_3$, 원시 표본 첨도 $\hat{\gamma}_4$(정규분포 $= 3$), 오일러-마스케로니 상수 $\gamma \approx 0.5772156649$, 표준정규 CDF/역함수 $\Phi$/$\Phi^{-1}$, 다중검정 기준 샤프 $SR_0 = \sqrt{\text{srVar}_{\text{eval}}}\cdot((1-\gamma)\Phi^{-1}(1-1/M)+\gamma\Phi^{-1}(1-1/(Me)))$($M \le 1$ 시 $SR_0 = 0$)에 대해 $z = (\widehat{SR}_{\text{eval}} - SR_0)\sqrt{T-1} / \sqrt{c_{\text{HAC}}\cdot\max\!\left(10^{-12},\, 1 - \hat{\gamma}_3\widehat{SR}_{\text{eval}} + \frac{\hat{\gamma}_4 - 1}{4}\widehat{SR}_{\text{eval}}^2\right)}$ 및 $\text{DSR} = \Phi(z)$를 산출합니다.
    - *누적 시행 횟수·실증 분산 집계 및 통과 임계값*: 시행 횟수 `cumulative_trials_m`($M$, `schema_version: 1` 9행 포함, `AUDIT_PASS`/`AUDIT_FAIL` 제외)과 실증 샤프 표본분산(`ddof = 1`)은 공통 연환산 공간(`Var(dev_sr_annual)`)에서 집계한 뒤 대상 전략의 `PeriodsPerYear`로 환산하되, 저변동 5건으로 $SR_0 \to 0$ 붕괴를 막기 위해 이론 귀무 분산 하한을 강제합니다(**`srVar_eval = max(Var(dev_sr_annual) / PeriodsPerYear, c_HAC / T)`**; $N < 5$ 또는 `annualSRVar <= 0`이면 `c_HAC / T` 폴백). `eval.EmpiricalSRVariance` 입력은 `dev` 단독 평가에서 기존 `ValidDevSRStrings(log, ac, maxSeq)`에 현재 `dev_sr_annual`을 1회 추가하고, **홀드아웃 P4에서는 Row 1 `TrialRecordV2`가 이미 반영된 `ValidDevSRStrings(log, ac, anchor.TrialSeq)`를 그대로 사용해 현재 시행의 이중 계상을 차단**합니다. P4 통과 임계값은 기존 `internal/court.MinDeflatedSharpeProb = 0.95`(`DSR >= 0.95`)를 계승합니다(전역 `trial_seq`는 체인 순번 유지).
- **`court.TrialRequest` & `court.Verdict` 공개 계약 (`internal/court/types.go`)**:

  ```go
  package court

  type TrialRequest struct {
      Track               string // "alpha" | "beta_audit" (빈 문자열 ""은 "alpha" 기본값; 그 외 미지원 값은 ErrInvalidTrack 거부)
      HypothesisID        string
      StrategyID          string
      SelectsByFilings    bool
      StrategyFactory     func() runtime.Strategy
      ValidateManifest    func(forward.ManifestMeta) error
      ValidateDevStream   func(forward.ManifestMeta, runtime.FactSource) error
      AssetSpecProvider   spec.AssetSpecProvider // nil 시 기본 Phase 1 규칙 사용
      StrategyCodeSHA256  string
      Registry            *spec.Registry
      FactFactory         forward.FactIteratorFactory
      DevManifestPath     string
      HoldoutManifestPath string
      HoldoutStart        string
      HoldoutEnd          string
      AssetClass          spec.AssetClass
      DefaultRealm        spec.Realm
      InstrumentRealms    map[spec.InstrumentID]spec.Realm // 다중 Realm 종목 라우팅
      InitialCapital      map[spec.Realm]map[spec.AssetID]fixed.Int128
      ReportingCurrency   spec.AssetID
      EvalReturnInterval  spec.ReturnInterval
      LiquidityPolicy     spec.LiquidityPolicy
      MaxParticipationBps fixed.Bps
      BenchmarkID         spec.InstrumentID
      PreregPath          string
      PreregSHA256        string
      TrialLog            TrialLog                    // CanonicalTrialLog 또는 ScratchTrialLog 불투명 핸들(VerifyOutputPaths 동일 핸들 공유, TOCTOU 차단)
      UnlockHoldout       bool
      Now                 func() time.Time            // 선택(nil 시 time.Now().UTC): 단위 테스트 결정론적 날짜·issued_at 주입
      ReceiptSigner       forward.ReceiptSigner       // 정규 --unlock-holdout 시 필수
      ReceiptKeyring      *forward.Keyring            // nil 시 forward.DefaultKeyring()
      TrialLogCheckpoint  *forward.TrialLogCheckpoint // nil 시 forward.DefaultTrialLogCheckpoint()
  }

  type Verdict struct {
      Status                  string
      Propositions            []forward.PropositionSummary
      Metrics                 forward.ReceiptMetrics
      HoldoutMetrics          *forward.ReceiptMetrics
      AuditMetrics            *forward.BetaAuditMetrics
      Receipt                 *forward.SignedReceiptV2
      DevEquityCurve          []timeline.EquityPoint
      UnderlyingPnL           map[string]runtime.UnderlyingPnL // internal/report 종목 귀속 입력
      FirstFillUs             int64                            // dev_report FirstFillDate
      RejectedCount           int                              // compare.go CompareRow 호환
      PeriodsPerYear          float64                          // FamilyDSR 재계산 입력
      AssetClassAnnualSRVar   float64                          // --family-trials 재계산 입력(AssetClass 실증 연환산 SR 분산; N < 5 시 0)
      AssetClassSRSampleCount int                              // --family-trials 재계산 입력(표본 수 N)
      QuarantinedDisclosures  []forward.QuarantinedDisclosureMeta
  }

  func Judge(ctx context.Context, req TrialRequest) (Verdict, error)
  ```

  - **`LiquidityPolicy == "auto"` `v2` 해석 규약**: `RunBacktest` 및 `court --track=alpha`에서는 `"auto"`가 항상 `"volume_cap"`으로 해석됩니다. `court --track=beta_audit`에서는 `AssetClass == KRX_EQUITY`이고 매니페스트의 거래 가능 종목(`TradableInstrumentKeys`) 전부가 `MarketType == "etf"`일 때 `"etf_lp"`로, 그 외(`equity` 포함 또는 타 자산군)에는 `"volume_cap"`으로 해석합니다. `TrialRecordV2.liquidity_policy`와 `ReceiptPayloadV2.liquidity_policy`에는 항상 해석 완료된 구체 값(`"volume_cap"` 또는 `"etf_lp"`)만 기록하며 리터럴 `"auto"`는 저장하지 않습니다.
  - `court.Judge(ctx, req)`는 완료된 모든 판정(`PROVEN_VALID`/`DEV_PASS`/`UNCOUNTED_PASS`/`REFUTED`/`AUDIT_PASS`/`AUDIT_FAIL`)에 대해 메타데이터 필드(`StrategyID`/`HypothesisID`/`AssetClass`/`ReportingCurrency`/`EvalReturnInterval`/`CumulativeTrialsM`/`DevManifestSHA256` 등)가 완비된 비-nil `Verdict.Receipt`(`SignatureBase64 == ""` 비서명 포함)를 항상 채우며, `MarshalVerdictJSON`/`MarshalDevReportJSON`/`FormatVerdict`는 해당 메타데이터를 `v.Receipt.Payload`에서 단일 참조합니다(`v.Receipt == nil`이면 `ErrMissingReceipt` 반환).

- **주입 포트 인터페이스 (`internal/forward/fact_stream.go` 단일 소유 → Tier 3 `parquet` 직접 구현, Tier 2→Tier 3 역의존 제거)**:

  ```go
  package forward

  type HoldoutUnlockToken struct {
      preregSHA256          string
      hypothesisID          string
      assetClass            spec.AssetClass
      holdoutManifestSHA256 string
      consumed              atomic.Bool // 1회성 소비 강제; NewHoldoutUnlockToken은 holdout_mint(internal/court) 전용
  }
  func NewHoldoutUnlockToken(preregSHA256, hypothesisID string, assetClass spec.AssetClass, holdoutManifestSHA256 string) (*HoldoutUnlockToken, error)
  // Consume은 manifestSHA256 일치 검증 + 원자적 1회 소비를 수행(holdout_read 모듈 internal/storage/parquet 호출용; archcheck가 비-holdout_read 참조 차단)
  func (t *HoldoutUnlockToken) Consume(manifestSHA256 string) error

  type RangeFilter struct {
      MinAvailUs     int64               // inclusive, 0 means unbounded
      MaxAvailUs     int64               // inclusive, 0 means unbounded
      Kinds          []timeline.FactKind // empty means all kinds
      InstrumentKeys []uint32            // empty means all instruments
  }

  type QuarantinedDisclosureMeta struct {
      RceptNo      string   `json:"rcept_no"`
      Family       string   `json:"family"`
      UnreadFields []string `json:"unread_fields"`
  }

  type ManifestMeta struct {
      ManifestSHA256         string
      Split                  string // "dev" | "holdout"
      AssetClass             spec.AssetClass
      BarInterval            string // "1m" | "5m" | "15m" | "1h" | "1d"
      HoldoutStart           string // split == "holdout" 시 필수 ("YYYY-MM-DD")
      HoldoutEnd             string // split == "holdout" 시 필수 ("YYYY-MM-DD")
      Interner               spec.InstrumentInterner
      PresentKinds           []timeline.FactKind // Row 1 이전 사전 검증용 전략-비의존 요약
      SeriesIDs              []string
      DisclosureRceptNos       []string
      DisclosureInstrumentKeys []uint32                    // FactDisclosure가 1건 이상 등장한 정렬 키 집합(SelectsByFilings Row 1 전 검증용)
      QuarantinedDisclosures   []QuarantinedDisclosureMeta // 홀드아웃 파티션 미열람 사전 로깅용
      TradableInstrumentKeys []uint32
      MinAvailUs             int64
      MaxAvailUs             int64
  }

  type FactIterator interface {
      Next() (timeline.Fact, bool)
      Err() error
      Close() error
  }

  type FactIteratorFactory interface {
      InspectManifest(manifestPath string) (ManifestMeta, error)                                                          // Parquet 파티션 미열람; manifest.json 메타·SHA256·구조 요약만 조회
      Open(manifestPath string, filter RangeFilter) (FactIterator, ManifestMeta, error)                                   // split == "dev" + 파티션 경로·SHA-256 검증
      OpenHoldout(token *HoldoutUnlockToken, manifestPath string, filter RangeFilter) (FactIterator, ManifestMeta, error) // 1회성 토큰 소비 + split == "holdout" + manifest/파티션 SHA-256 검증
      Close() error                                                                                                       // 유계 LRU verified fd 캐시 정리(EMFILE 방지)
  }

  // 루트 파사드(package parangsae, holdout_read 미보유) 인메모리 RunCourt 전용 팩토리 생성자
  // 내부 OpenHoldout은 항상 ErrHoldoutUnsupported를 반환(fail-closed)
  var ErrHoldoutUnsupported = errors.New("forward: holdout unsupported on in-memory fact factory")
  func NewMemoryFactIteratorFactory(facts []timeline.Fact, meta ManifestMeta) FactIteratorFactory

  // internal/forward/receipt_signer.go (PR 1a 사전 생성 — secrets/signing_key.go 및 court 공용)
  type ReceiptSigner interface {
      KeyID() string
      PublicKey() []byte // 32-byte raw Ed25519 공개키(Row 1 이전 내장 court_pubkeys.json 바이트 대조용)
      Sign(signingInput []byte) (sig []byte, err error)
  }
  ```

  - **Commit-Before-Peek 홀드아웃 사전 검증 & 1회성 토큰 수명주기**:
    - *서명기·키링·체크포인트 주입*: 정규 `--unlock-holdout`(비-`--scratch-trial-log`) 시 `cmd/parangsae/court.go`(`courtInputValidators`에 `internal/secrets` 허용)가 `ReceiptSigner`를 로드해 `court.TrialRequest.{ReceiptSigner, ReceiptKeyring [nil 시 DefaultKeyring()], TrialLogCheckpoint [nil 시 DefaultTrialLogCheckpoint()]}`에 주입합니다(Tier 2 `internal/court`는 `internal/secrets` 비임포트).
    - *Row 1 전 `InspectManifest` 사전 검증*: `court.Judge`는 Row 1(`HOLDOUT_UNLOCKED`) `fsync` **전에** `InspectManifest`만으로 다음을 검증하며 실패 시 홀드아웃 미소진·종료 `2` 거부(dev 심화 검증은 `ValidateDevStream(meta, src)` 분리): (1) `split == "holdout"`, 기간 비겹침, `HoldoutStart <= HoldoutEnd`, `AssetClass` 캘린더 `MinAvailUs >= lowerBound && MaxAvailUs < upperBound`, (2) dev/holdout `DisclosureRceptNos`(`RceptNo ∪ Supersedes`) 비겹침·`QuarantinedDisclosures` 사전 로깅·인턴 일치·공유 심볼 검증(`SelectsByFilings == false` 시 `dev.TradableInstrumentKeys ∩ holdout.TradableInstrumentKeys != ∅`, `SelectsByFilings == true` 시 비상호 배타 불요 대신 `len(holdout.TradableInstrumentKeys ∩ holdout.DisclosureInstrumentKeys) > 0`; `checkHoldoutMarkets`/`tradesInAccount`는 `AssetClass`·다중 `Realm`[`InstrumentRealms`, `InitialCapital`] 검증으로 전환)·`strategyDescriptor.ValidateManifest(meta)`·`ManifestSHA256`, (3) 정규 `--unlock-holdout` 시 `req.ReceiptSigner != nil`, `kr.LookupActive(signer.KeyID())`, `bytes.Equal(activePubKey, signer.PublicKey())`.
    - *1회성 토큰 & 행 재검증*: Row 1 `fsync` 후에만 `internal/court`(`holdout_mint`)가 최대 36회 하위 실행마다 새 `*forward.HoldoutUnlockToken`을 발급해 `OpenHoldout`에 전달하며 소비 중 행 단위 `[lowerBound, upperBound)` 및 `Disclosure` doc ID 비겹침을 재검증합니다.
  - P1 미래 변이 2-pass 스트리밍: (1) Pass 1에서 `TelemetrySink`가 동일 `AvailUs` 스텝을 말미 최종 `RollingHash`와 `HasStateMutation = OR_steps(hasStateMutation)` 1건으로 병합해 `RunResult.PrefixCheckpoints`(최대 256건 `{AvailUs, Hash, IsDecision, HasStateMutation}`)를 수집, 최대 32개 컷오프(절반 최대 16개는 `HasStateMutation == true` 우선) 선정. (2) Pass 2에서 각 컷오프 `cp`마다 `Open`/`OpenHoldout`(새 1회성 토큰)을 `MutatingFactIterator`로 감싸 `RunConfig{PrefixHashCutoffUs: cp.AvailUs, StopAfterExtraTimestamps: 2}` 재실행 → `PrefixRollingHash == cp.Hash` O(1) 비교로 과거 상태·k-way 경계·`ObservedInterner` 무누수 검증 후 `2`개 변이 타임스탬프 스모크 진행 뒤 조기 종료.

#### 8.3 Ed25519 서명 영수증 규약, 라이브 스펙 호환성 & 3계층 코드 버전

- **Ed25519 서명 영수증 규약, 라이브 스펙 호환성, 3계층 코드 버전 범위 ([D9](#resolved-design-decisions), [D10](#resolved-design-decisions)) & `--allow-unverified` 제거**:
  - **`SignedReceiptV2` JSON 봉투 및 서명 순서**: `{"schema_version": 2, "payload": { ... }, "signature_base64": "..."}` 구조이며(`signature_base64`는 `omitempty` — 비서명 `--scratch-trial-log`·미통과 판정에서는 생략), `Court`는 정규 서명 `PROVEN_VALID` 영수증 발급 시 다음 순서로 순환 없이 서명합니다: (1) `payload.key_id = signer.KeyID()` 및 `payload.issued_at = nowUTC.Format(time.RFC3339)` 설정, (2) `raw, err := json.Marshal(payload)` 후 `canonical, ok := forward.CanonicalJSONBytes(raw)`(UTF-8 키 정렬·중복 키 거부·`no_float` 10진 안전 정규 JSON), (3) `verdict_sha256 = sha256(canonical)`, (4) Row 2 `HoldoutResultV2` 기록, (5) `sig, err := signer.Sign(append([]byte("parangsae:receipt:v2\n"), canonical...))`. `--receipt-out` 파일 직렬화(`MarshalVerdictJSON`)는 기존 `scripts/verify.sh:same_judgement`의 행 단위 정규식 필터와 호환되도록 `json.MarshalIndent(v.Receipt, "", "  ")` 1-키 1-행 들여쓰기 JSON을 출력합니다.
  - **`SignedReceiptV2.payload` 필드 규약 및 공유 검증 DTO (`internal/forward/receipt_schema.go`, `no_float` 10진 문자열)** (`--receipt-out`은 `SignedReceiptV2` 단일 파일을 출력하며, `Metrics`/`HoldoutMetrics`/`AuditMetrics`/`Propositions`를 포함해 Ed25519 서명과 `scripts/verify.sh receipts`/`bench` 수치 회귀 검증을 동시 충족; 공통 필드는 `omitempty` 없이 항상 직렬화하고 말미 `key_id`/`issued_at`만 비서명 `--scratch-trial-log` 바이트 결정성을 위해 `omitempty`):

    ```go
    type ReceiptMetrics struct {
        FinalEquity string `json:"final_equity"`
        NetExcess   string `json:"net_excess"`
        RFEnd       string `json:"rf_end"`
        Sharpe      string `json:"sharpe"` // DSRResult.AnnualSharpe (비-HAC 연환산 초과수익률 샤프, dev_sr_annual과 동일)
        DSR         string `json:"dsr"`
        MaxDrawdown string `json:"max_drawdown"`
        WinRate     string `json:"win_rate"` // WinningTradeCount / TradeCount
        PnLHHI      string `json:"pnl_hhi"`  // 허핀달-허쉬만 지수(HHI): 비-FX 실거래 기초자산(!strings.HasPrefix(u, "FX:")) 중 underlyingExcess(u) > 0 비중 제곱합 Σ s_u^2(양(+) 합계 0 시 "0")
        TradeCount  int    `json:"trade_count"`
        FillCount   int    `json:"fill_count"`
    }
    type BetaAuditMetrics struct {
        RawAnnualSharpe    string `json:"raw_annual_sharpe"`
        ExcessAnnualSharpe string `json:"excess_annual_sharpe"`
        TotalReturn        string `json:"total_return"` // FinalEquity / InitialEquity - 1
        CAGR               string `json:"cagr"`
        AnnualVol          string `json:"annual_vol"`
        BenchmarkSymbol    string `json:"benchmark_symbol"`
        BenchmarkCAGR      string `json:"benchmark_cagr"`
        BenchmarkSharpe    string `json:"benchmark_sharpe"` // 연환산 벤치마크 원시 샤프(RawValues 기준)
        TrackingError      string `json:"tracking_error"`
        InformationRatio   string `json:"information_ratio"`
        Beta               string `json:"beta"`
        MaxDrawdown        string `json:"max_drawdown"`
        Turnover           string `json:"turnover"` // (Σ |FillNotional| / 2) / AvgEquity × (PeriodsPerYear / EvalPeriods)
        RejectedCount      int    `json:"rejected_count"`
        ZeroFillReason     string `json:"zero_fill_reason"`
    }
    type PropositionSummary struct {
        ID             string `json:"id"` // "P1".."P4"
        Passed         bool   `json:"passed"`
        Summary        string `json:"summary"`
        Counterexample string `json:"counterexample"`
    }
    type TrialLogAnchor struct {
        TrialSeq     int    `json:"trial_seq"`
        RecordSHA256 string `json:"record_sha256"`
        Canonical    bool   `json:"canonical"`
    }
    type JudgedCostFloors struct {
        QuoteAsset                    spec.AssetID               `json:"quote_asset"`
        MarginAsset                   spec.AssetID               `json:"margin_asset"`
        SettlementCycle               spec.SettlementCycle       `json:"settlement_cycle"`
        MakerFeeBps                   fixed.Bps                  `json:"maker_fee_bps"`
        TakerFeeBps                   fixed.Bps                  `json:"taker_fee_bps"`
        SlippageBps                   fixed.Bps                  `json:"slippage_bps"`
        NXTSlippageExtraBps           fixed.Bps                  `json:"nxt_slippage_extra_bps"`
        DefaultBorrowFeeBps           fixed.Bps                  `json:"default_borrow_fee_bps"`
        MinEffectiveSellTaxBps        fixed.Bps                  `json:"min_effective_sell_tax_bps"` // 심사 구간 [dev_start, holdout_end] 전 거래일 실효 거래세율 최솟값(krx_equity_statutory 일별 법정 세율 평가 포함)
        DividendWithholdingTaxBps     fixed.Bps                  `json:"dividend_withholding_tax_bps"`
        AllowShort                    bool                       `json:"allow_short"`
        ShortInitialMarginBps         fixed.Bps                  `json:"short_initial_margin_bps"`
        ShortMaintenanceCollateralBps fixed.SignedBps            `json:"short_maintenance_collateral_bps"`
        ShortMaturityDays             int                        `json:"short_maturity_days"`           // AllowShort 시 심사 최장 만기(<= 라이브 만기 검증)
        CollateralHaircutBps          fixed.Bps                  `json:"collateral_haircut_bps"`
        MarginCollateralHaircutBps    map[spec.AssetID]fixed.Bps `json:"margin_collateral_haircut_bps"` // VenueSpec 교차 담보 자산별 심사 최저 헤어컷(>= 라이브 헤어컷 검증)
        MarginMode                    spec.MarginMode            `json:"margin_mode"`
        FundingIntervalDuration       string                     `json:"funding_interval_duration"`
        ExecutionCalendar             string                     `json:"execution_calendar"`
        UnderlyingReferenceCalendar   string                     `json:"underlying_reference_calendar,omitempty"`
        MarginTierSnapshots           [][]spec.MarginTier        `json:"margin_tier_snapshots"` // 심사 구간 활성 티어 스냅샷 목록 보존(연속성 유지, 라이브 비교 시 경계 합집합 점별 평가)
    }
    type ReceiptCostModel struct {
        FeeBpsSource         string                                 `json:"fee_bps_source"`         // "listing_spec_effective_dated"
        SlippageModel        string                                 `json:"slippage_model"`         // "fixed_bps_plus_nxt_extra"
        BorrowFeeSource      string                                 `json:"borrow_fee_source"`      // "listing_spec_default_borrow_bps"
        FundingMultiplier    int                                    `json:"funding_multiplier"`     // 1
        JudgedCostFloors     map[spec.InstrumentID]JudgedCostFloors `json:"judged_cost_floors"`     // 고정 유니버스 전략(selects_by_filings == false)
        JudgedTemplateFloors map[string]JudgedCostFloors            `json:"judged_template_floors"` // 공시 동적 전략(selects_by_filings == true): 키 "<VenueID>:<MarketType>:<Board>:*" (예: "KRX:equity:KOSPI:*")
    }
    type ExpectedCodeVersions struct { Court, Strategy, AssetSpec string }
    type Keyring struct {
        SchemaVersion int            `json:"schema_version"`
        Keys          []KeyringEntry `json:"keys"`
    }
    type KeyringEntry struct {
        KeyID        string  `json:"key_id"`
        PubKeyBase64 string  `json:"pubkey_base64"`
        CreatedAt    string  `json:"created_at"`
        RevokedAt    *string `json:"revoked_at"`
    }
    type TrialLogCheckpoint struct {
        PrefixBytes  int64  `json:"prefix_bytes"`
        PrefixSHA256 string `json:"prefix_sha256"`
    }
    type VerifiedReceiptV2 struct { Payload ReceiptPayloadV2; PayloadSHA256 string; KeyID string }
    type SignedReceiptV2 struct {
        SchemaVersion   int              `json:"schema_version"` // 2
        Payload         ReceiptPayloadV2 `json:"payload"`
        SignatureBase64 string           `json:"signature_base64,omitempty"`
    }

    type ReceiptPayloadV2 struct {
        Track                   string                                 `json:"track"`                     // "alpha" | "beta_audit"
        VerdictStatus           string                                 `json:"verdict_status"`            // PROVEN_VALID|DEV_PASS|UNCOUNTED_PASS|REFUTED|AUDIT_PASS|AUDIT_FAIL
        PropositionsPassed      []string                               `json:"propositions_passed"`       // PROVEN_VALID 시 ["P1","P2","P3","P4"]
        Propositions            []PropositionSummary                   `json:"propositions"`              // P1..P4 판정 요약·반례
        Metrics                 ReceiptMetrics                         `json:"metrics"`                   // dev 또는 평가 본체 10진 지표
        HoldoutMetrics          *ReceiptMetrics                        `json:"holdout_metrics"`           // 홀드아웃 실행 시 비-nil, 그 외 null
        AuditMetrics            *BetaAuditMetrics                      `json:"audit_metrics"`             // track == "beta_audit" 시 비-nil, 그 외 null
        CumulativeTrialsM       int                                    `json:"cumulative_trials_m"`
        HypothesisID            string                                 `json:"hypothesis_id"`
        StrategyID              string                                 `json:"strategy_id"`
        SelectsByFilings        bool                                   `json:"selects_by_filings"`
        CanonicalSpecSHA256     string                                 `json:"canonical_spec_sha256"`
        CourtCodeVersion        string                                 `json:"court_code_version"`        // 전역 커널 64-hex SHA-256
        StrategyCodeSHA256      string                                 `json:"strategy_code_sha256"`      // 전략+도달 signal 64-hex SHA-256
        AssetSpecCodeSHA256     string                                 `json:"asset_spec_code_sha256"`    // Phase 3 형제 패키지 해시, KRX/CEX는 ""
        PreregSHA256            string                                 `json:"prereg_sha256"`
        DevManifestSHA256       string                                 `json:"dev_manifest_sha256"`
        HoldoutManifestSHA256   string                                 `json:"holdout_manifest_sha256"`
        TrialLogAnchor          *TrialLogAnchor                        `json:"trial_log_anchor"`          // 로그 기록 시(alpha 정규/스크래치 및 beta_audit --scratch-trial-log) 1행 앵커; 무로그(기본 beta_audit 및 parangsae.RunCourt 무로그 alpha) 시 null
        UniverseSpecSHA256      string                                 `json:"universe_spec_sha256"`      // 정렬 universe별 {instrument_spec, venue_spec, listings[]} 정규 JSON 64-hex SHA-256(심사 재현 앵커)
        AssetClass              spec.AssetClass                        `json:"asset_class"`
        Universe                []spec.InstrumentID                    `json:"universe"`                  // 정렬된 거래 가능 종목 집합(dev 단독: dev.TradableInstrumentKeys, 홀드아웃: dev ∪ holdout; --benchmark 지정 거래 가능 종목도 포함 유지, 비거래 지수 벤치마크는 FactSeries 사용)
        InstrumentRealms        map[spec.InstrumentID]spec.Realm       `json:"instrument_realms"`         // 백테스트 종목→Realm 라우팅(라이브 (VenueID, MarketTypeSet) 자본 상한 대조용)
        InitialCapital          map[spec.Realm]map[spec.AssetID]string `json:"initial_capital"`
        InitialCapitalReporting string                                 `json:"initial_capital_reporting"` // PROVEN_VALID·홀드아웃 실행은 holdout 첫 EvalReturnInterval 경계 이하 최초 관측 FXRate(t_0), dev 단독 실행은 dev 기준 환산 ReportingCurrency 총 초기 자본(비-기준통화 FX 누락 시 fail-closed; 라이브 자본 상한 대조용)
        ReportingCurrency       spec.AssetID                           `json:"reporting_currency"`
        BarInterval             string                                 `json:"bar_interval"`
        EvalReturnInterval      spec.ReturnInterval                    `json:"eval_return_interval"`      // "1d" | "1h"
        LiquidityPolicy         spec.LiquidityPolicy                   `json:"liquidity_policy"`
        MaxParticipationBps     fixed.Bps                              `json:"max_participation_bps"`
        CostModel               ReceiptCostModel                       `json:"cost_model"`
        QuarantinedDisclosures  []QuarantinedDisclosureMeta            `json:"quarantined_disclosures"`   // 비어 있으면 [] 직렬화
        HoldoutStart            string                                 `json:"holdout_start"`             // "YYYY-MM-DD"
        HoldoutEnd              string                                 `json:"holdout_end"`               // "YYYY-MM-DD"
        KeyID                   string                                 `json:"key_id,omitempty"`          // 정규 서명 PROVEN_VALID 전용
        IssuedAt                string                                 `json:"issued_at,omitempty"`       // RFC 3339 UTC, 정규 서명 PROVEN_VALID 전용
    }
    ```

  - **`internal/report` 스트리밍 계약 & `--dev-report-out` (`DevReportV2`)**: `internal/report`는 `*timeline.Stream` 대신 `forward.FactIteratorFactory`·`DevManifestPath`·`BenchmarkID spec.InstrumentID`·`EvalReturnInterval`을 받아 스트리밍으로 HTML 티어시트·종목 귀속(`RunResult.UnderlyingPnL` 입력)을 생성하며, `cmd/parangsae/court_output.go`의 경로 쓰기 검증과 아티팩트 파일 출력은 `internal/report.{VerifyWritablePath,WriteArtifactFile}`에 위임합니다:

    ```go
    package report // v2 public streaming & artifact API (internal/report)

    type CompareCandidate struct {
        CLIKey, StrategyID string
        SelectsByFilings   bool
        StrategyFactory    func() runtime.Strategy
        ValidateManifest   func(forward.ManifestMeta) error
        ValidateDevStream  func(forward.ManifestMeta, runtime.FactSource) error
        AssetSpecProvider  spec.AssetSpecProvider
        StrategyCodeSHA256 string
    }
    type CompareRequest struct {
        Track               string // "beta_audit" | "alpha"
        AssetClass          spec.AssetClass
        Registry            *spec.Registry
        FactFactory         forward.FactIteratorFactory
        DevManifestPath     string
        DefaultRealm        spec.Realm
        InstrumentRealms    map[spec.InstrumentID]spec.Realm
        InitialCapital      map[spec.Realm]map[spec.AssetID]fixed.Int128
        ReportingCurrency   spec.AssetID
        EvalReturnInterval  spec.ReturnInterval
        LiquidityPolicy     spec.LiquidityPolicy
        MaxParticipationBps fixed.Bps
        BenchmarkID         spec.InstrumentID
        PreregPath          string
        TrialLog            court.TrialLog
        Candidates          []CompareCandidate
    }
    type CompareRow struct {
        Rank                                  int
        StrategyID, VerdictStatus             string
        FinalEquity, NetExcess, CAGR, WinRate string
        RawSharpe, Sharpe, DSR, MaxDrawdown   string // RawSharpe: RawAnnualSharpe, Sharpe: DSRResult.AnnualSharpe (연환산 초과수익률 샤프)
        TradeCount, FillCount, RejectedCount  int
        EquityCurve                           []timeline.EquityPoint
    }
    type CompareReport struct {
        Track             string
        AssetClass        spec.AssetClass
        ReportingCurrency spec.AssetID
        BenchmarkID       spec.InstrumentID
        DevManifestSHA256 string
        BenchmarkCurve    []timeline.EquityPoint
        Rows              []CompareRow
    }

    type BenchmarkCurveRequest struct {
        Factory      forward.FactIteratorFactory
        ManifestPath string
        BenchmarkID  spec.InstrumentID
        Interval     spec.ReturnInterval
        Calendar     spec.Calendar
    }

    func RunCompare(ctx context.Context, req CompareRequest) (CompareReport, error)
    func FormatCompareTable(rep CompareReport) string
    func ExtractBenchmarkCurve(req BenchmarkCurveRequest) ([]timeline.EquityPoint, error)
    func RenderInternalHTML(verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) ([]byte, error)
    func WriteInternalHTMLFile(path string, verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) error
    func WriteCompareHTMLFile(path string, rep CompareReport) error
    func VerifyWritablePath(path string) error
    func WriteArtifactFile(path string, data []byte) error
    ```

    `--dev-report-out`은 아래 `DevReportV2` 정규 10진 문자열 JSON을 출력합니다:

    ```go
    package court // internal/court/dev_report.go

    type DevReportRisk struct {
        FirstFillDate    string `json:"first_fill_date"` // AssetClass -> Calendar 기준 거래일("YYYY-MM-DD", KRX_EQUITY KST / US_EQUITY NYSE / 24x7 UTC)
        AnnualVolatility string `json:"annual_volatility"`
        MaxDrawdown      string `json:"max_drawdown"`
    }
    type DevReportPoint struct {
        AvailUs     int64  `json:"avail_us"`
        Equity      string `json:"equity"`
        RFBenchmark string `json:"rf_benchmark"`
    }
    type DevReportV2 struct {
        SchemaVersion       int              `json:"schema_version"` // 2
        Status              string           `json:"status"`
        StrategyID          string           `json:"strategy_id"`
        HypothesisID        string           `json:"hypothesis_id"`
        AssetClass          spec.AssetClass  `json:"asset_class"`
        ReportingCurrency   spec.AssetID     `json:"reporting_currency"`
        FinalEquity         string           `json:"final_equity"`
        NetExcess           string           `json:"net_excess"`
        RFEnd               string           `json:"rf_end"`
        FamilyTrials        int              `json:"family_trials"`
        FamilyDSR           string           `json:"family_dsr"`
        RealizedRisk        *DevReportRisk   `json:"realized_risk"` // 0체결 또는 수익률 2건 미만 시 null(기존 dev_report_test.go 호환)
        EquityCurve         []DevReportPoint `json:"equity_curve"`
        CourtCodeVersion    string           `json:"court_code_version"`
        StrategyCodeSHA256  string           `json:"strategy_code_sha256"`
        AssetSpecCodeSHA256 string           `json:"asset_spec_code_sha256"`
        DevManifestSHA256   string           `json:"dev_manifest_sha256"`
    }
    ```

  - **바이너리 내장 공개키 (`internal/forward/keys/court_pubkeys.json`) & 체크포인트 (`trial_log_checkpoint.json`)**: PR 1a 초기 커밋에서 `court_pubkeys.json`은 `{"schema_version": 2, "keys": []}`(단위 테스트는 `NewReceiptVerifier`에 임시 키링 주입), `trial_log_checkpoint.json`은 위 체크포인트 가드레일에 명시한 기커밋 9행 값으로 커밋하며 `internal/forward/receipt_verify.go`가 `//go:embed`로 바이너리에 직접 내장합니다. `NewReceiptVerifier`/`DefaultReceiptVerifier`는 초기 빈 키링(`keys: []`)에서의 검증기 생성 자체는 허용하되, 빈 키링 상태의 모든 `Verify` 및 정규 `--unlock-holdout` 호출은 `ErrEmptyKeyring`/`ErrUnknownKeyID`로 fail-closed 거부합니다. 연구자가 첫 정규 `--unlock-holdout`을 실행하기 전, 표준 `openssl genpkey -algorithm ED25519`로 생성한 `32 B` 시드를 `~/.config/parangsae/receipt_signing.key`(`0600`, `{"key_id":"...","seed_base64":"..."}`)에 배치하고 대응 공개키 엔트리(`{"key_id":"...","pubkey_base64":"...","created_at":"RFC3339","revoked_at":null}`)를 `court_pubkeys.json`에 커밋합니다. 외부 신뢰 타임스탬프 기관(TSA, Time-Stamping Authority)이 없는 로컬 환경에서 `issued_at` 백데이팅 우회를 차단하기 위해, **`revoked_at != null`인 `key_id`의 서명은 `issued_at`과 무관하게 거부합니다**.
  - **검증 시그니처(`ReceiptVerifier`), 전략·라이브 스펙 호환성 검증 및 Phase 1 서명 경계**:
    - `internal/forward/receipt_verify.go`는 `ForTest*` 금지(`prod_no_fortest`)를 준수하는 정식 프로덕션 타입 `ReceiptVerifier`와 아래 시그니처·센티넬 에러를 제공합니다(`internal/forward.VerifyReceipt(raw, expected, trialLogPath)`는 `DefaultReceiptVerifier().Verify(...)`에 위임; `cmd/parangsae/live.go`·`internal/execution`은 `VerifyReceipt`만 호출, 외부 테스트는 `NewReceiptVerifier`로 임시 키링·체크포인트 주입):

      ```go
      const MaxReceiptBytes = 1 << 20 // 1 MiB (기존 internal/execution/receipt.go 상한 이관)
      var (
          ErrInvalidReceipt      = errors.New("forward: invalid receipt")
          ErrEmptyKeyring        = errors.New("forward: receipt verification keyring is empty")
          ErrUnknownKeyID        = errors.New("forward: unknown receipt signing key_id")
          ErrRevokedKey          = errors.New("forward: receipt signing key is revoked")
          ErrCheckpointMismatch  = errors.New("forward: trial log does not match embedded checkpoint prefix")
          ErrCodeVersionMismatch = errors.New("forward: receipt code version mismatch")
      )
      func DefaultKeyring() *Keyring
      func DefaultTrialLogCheckpoint() *TrialLogCheckpoint
      func (k *Keyring) LookupActive(keyID string) ([]byte, error)
      func (cp *TrialLogCheckpoint) VerifyFile(path string) error
      func DefaultReceiptVerifier() *ReceiptVerifier
      func NewReceiptVerifier(kr Keyring, cp TrialLogCheckpoint) (*ReceiptVerifier, error)
      func (v *ReceiptVerifier) Verify(raw []byte, expected ExpectedCodeVersions, trialLogPath string) (*VerifiedReceiptV2, error)
      func VerifyReceipt(raw []byte, expected ExpectedCodeVersions, trialLogPath string) (*VerifiedReceiptV2, error)
      ```

    - 검증기는 기존 `internal/execution/receipt_json.go` 5대 엄격 JSON 불변식(**`MaxReceiptBytes`(1 MiB), 깊이 `64`, 전 중첩 객체 `strings.EqualFold` 중복 키 거부, `DisallowUnknownFields()`, 후행 `io.EOF`**)을 적용해 파서 불일치를 차단한 뒤, 내장 공개키 Ed25519 서명·`verdict_status == "PROVEN_VALID"`·`liquidity_policy == "volume_cap"`(`"etf_lp"`·미해석 `"auto"` 거부)·`ExpectedCodeVersions{Court, Strategy, AssetSpec}` 일치를 확인합니다. `Court`는 2행 `HoldoutResultV2` 기록 성공 후에만 서명 영수증을 발급하며 `trialLogPath == ""`이면 내장 공개키 서명을 신뢰하고, `--trial-log <path>` 지정 시 `!symlink`·`ReadTrialLog` 체인·`TrialLogCheckpoint`·1행 `trial_log_anchor`·2행 `HoldoutResultV2.verdict_sha256` 및 `payload.cumulative_trials_m == HoldoutResultV2.cumulative_trials_m == CountByAssetClass(log, payload.asset_class, anchor.trial_seq)`(`schema_version == 1` 기커밋 행 및 `schema_version == 2 && record_kind == "TRIAL"` 중 `trial_seq <= anchor.trial_seq && status ∉ {"AUDIT_PASS","AUDIT_FAIL"}`, `"HOLDOUT_RESULT"` 제외)를 교차 대사합니다.
    - `internal/execution/reducer_live.go`는 영수증 서명 통과 후 실행 대상 전략 및 `ReconcileLiveSpecs` 완료 스펙과 다음 규칙으로 **온라인 스펙 호환성 검증**(`--mode=live` 필수, `--mode=paper`에서 `--receipt` 제공 시 동일 적용)을 수행합니다(`universe_spec_sha256`는 심사 시점 재현 앵커로 보존하며 사후 거래소 `LotStep`/`MinNotional` 개정 시 영수증이 무효화되지 않도록 과거 전체 `listings[]` 해시 완전 일치를 강제하지 않음):
      1. *고정 메타 일치*: `strategy_id`, `canonical_spec_sha256`, `asset_class`, `selects_by_filings`, `reporting_currency`, `bar_interval`의 완전 일치를 검증합니다(`eval_return_interval`은 `Court` 통계 평가 주기 메타데이터이며 온라인 실행은 `bar_interval` 기준으로 구동하므로 온라인 일치 대상에서 제외).
      2. *유니버스 검증*: `selects_by_filings == false`이면 `universe` 종목 집합 완전 일치를 검증합니다. `selects_by_filings == true`(공시 전략 `tender`/`rights`/`buyback_cliff`/`dividend_carry`/`cb_refix` 및 보류 `nxt_post_disclosure`)이면 기동 시 `cost_model.judged_template_floors`의 모든 템플릿 키가 로컬 `listings.json` 허용 KRX 템플릿(`VenueID == "KRX"`, `MarketType ∈ {"equity", "etf"}`)에 존재하고 3(a)–(b) 하한을 만족함을 검증하며, 장중 최초 등장 동적 종목은 `PRE_SUBMIT` 직전 해당 `"<VenueID>:<MarketType>:<Board>:*"` 키의 `judged_template_floors` 존재 여부와 세션당 1회 캐시된 `FetchVenueMeta`+`ReconcileLiveSpecs`를 통과해야 합니다(미심사 보드·거래정지·보드 불일치 시 `FactOrderReject(reason_code="spec_reconcile_failed")`).
      3. *불변 계약 속성, 자본 상한 & 점별 보수적 비용·증거금 하한*: 각 대상 종목에 대해 `selects_by_filings == false`이면 `cost_model.judged_cost_floors[id]`, `selects_by_filings == true`이면 해석된 `Board`의 템플릿 키 `cost_model.judged_template_floors["<VenueID>:<MarketType>:<Board>:*"]`를 조회합니다. 심사 집계 구간은 `UnlockHoldout == true`일 때 `[dev.MinAvailUs, holdout.MaxAvailUs]`, `UnlockHoldout == false`일 때 `[dev.MinAvailUs, dev.MaxAvailUs]`로 확정합니다. 이 구간에 걸친 활성 `ListingSpec` 스냅샷 전체의 최저 수수료·슬리피지·대차·담보·헤어컷(`MarginCollateralHaircutBps` 포함)과 최장(`max`) `ShortMaturityDays`를 집계하고, `SellTaxSchedule == "krx_equity_statutory"`는 구간 내 전 거래일 법정 세율 최솟값을 `MinEffectiveSellTaxBps`로 기록하며 `MarginTierSnapshots`는 활성 스냅샷 목록을 그대로 보존합니다. 온라인 스펙 호환성 검증은 다음 네 항목을 확인하며 심사 가정이 온라인 거래소 스펙보다 낙관적이면 fail-closed 거부합니다:
         - (a) 불변 계약 속성(`VenueID`, `MarketType`, `QuoteAsset`, `MarginAsset`, `MarginMode`, `FundingIntervalDuration`, `SettlementCycle`, `ExecutionCalendar`[실효 해석값], `UnderlyingReferenceCalendar`, `AssetClass`, `AllowShort`)이 일치함을 확인합니다.
         - (b) `MinEffectiveSellTaxBps >= liveEffectiveSellTaxBps`, `DividendWithholdingTaxBps >= liveDividendWithholdingTaxBps`, 심사·온라인 양측 자산 키 합집합(`keys(judged) ∪ keys(live)`) 전 자산에 대해 `spec.HaircutOrDefault(judged, asset) >= spec.HaircutOrDefault(live, asset)`(미등록 키 일괄 `fixed.BpsFull` [`10000`] 반환, `venues.json` 담보 적격 현금·스테이블코인 명시적 `0` 등록, Go 제로값 `0` 폴백 금지), `AllowShort == true`일 때 `ShortMaturityDays <= liveShortMaturityDays`, 및 각 비용·담보 하한이 온라인 활성 값 이상임을 확인합니다.
         - (c) 영수증 자본으로 도달 가능한 최대 명목 상한 `N_cap = min(max_s(judgedTopMaxNotional), capitalReachableNotional)`(`capitalReachableNotional = (VenueID, MarketTypeSet) 영수증 초기 자본 × maxJudgedLeverage`, `FXLookup` 환산)을 산출해 `liveTopMaxNotional >= N_cap`을 확인하고, `MarginTierSnapshots` 전체와 온라인 `MarginTiers`의 모든 티어 경계 `b`에 대한 점 집합 `({1 ULP} ∪ {b, b + 1 ULP}) ∩ (0, N_cap]`(첫 티어 좌측 끝점 `1 ULP` 및 구간 경계 불연속점 양측 검증)의 각 점 `N`에서 유효 스냅샷 집합 `{s : N <= top_s}`에 대해 거래소별 `cfg.AssetSpecProvider.MarginRules()[venueID]`(미등록 시 `internal/ledger` 기본 `MarginRule`)로 평가한 `min_{s: N <= top_s} IM_s(N) >= IM_live(N)`, `min_{s: N <= top_s} MM_s(N) >= MM_live(N)`, `max_{s: N <= top_s} MaxLeverage_s(N) <= MaxLeverage_live(N)`을 확인합니다.
         - (d) 온라인 초기 운용 자본 상한을 아래 규칙으로 검증합니다:
           - *단일/멀티-`Realm` 매칭*: 영수증 `InstrumentRealms`·`InitialCapital`에서 `Env`-무관 `(VenueID, MarketTypeSet)`별 자산 합계를 도출해 매칭하며, 동일 자산 구성 시 원통화 직접 비교(`PaidInCapital[key][asset] <= receiptInitial[key][asset]`)를 우선 적용해 백테스트 Spot 자본의 온라인 Perp 전용을 차단합니다.
           - *동적 공시 전략(`selects_by_filings == true`)*: 기동 시 `--universe`가 비어 있으므로 `VenueID == "KRX"`(`MarginCashOnly` `Realm` / 허용 KRX 템플릿 마켓 유형) 기준으로 매칭합니다.
           - *다통화 환산 적용 시점*: `FXRate` 환산 비교(`<= InitialCapitalReporting`)는 미부트스트랩 신규 `Realm` 최초 기동(초과 시 종료코드 `2`)과 장중 양(+)의 `"external_cashflow"` 입금(멀티-`Realm` `(VenueID, MarketTypeSet)`별 원통화 상한도 함께 재검증, 초과 시 `HaltCapitalCap` 래치, Step 2 대사·비상청산 허용)에만 적용해 환율 변동만으로 기존 계좌 재기동이 봉쇄되지 않게 합니다.
           - *KIS 멀티슬리브 & 주문 상한*: KIS `--sleeves-config`는 슬리브별 강제 상한 `allocated_capital`로 비교하고(실시간 `AccountEquity` 미사용), 온라인 `--max-order-notional`은 `ReportingCurrency` 환산 기준 `MarginCashOnly` 계좌는 `max_order_notional <= InitialCapitalReporting`, 마진/파생(`MarginCross`/`MarginIsolated`) 계좌는 `max_order_notional <= InitialCapitalReporting × maxJudgedLeverage`를 검증합니다(`MaxParticipationBps`는 시뮬레이션 유동성 가정으로 영수증에 기록).
    - `internal/secrets/signing_key.go`(Go stdlib `crypto/ed25519`, `internal/secrets/file_read.go`의 `ReadSecureFile` 공용 헬퍼 사용)는 `DefaultSigningKeyPath() (string, error)`(`PARANGSAE_SIGNING_KEY_FILE` → `~/.config/parangsae/receipt_signing.key` 해석, `cmd` `no env` 준수), `LoadReceiptSigningKey(path string) (forward.ReceiptSigner, error)`(`path == ""` 시 `DefaultSigningKeyPath()` 내부 호출) 및 센티넬 에러 `ErrSigningKeyPermission`·`ErrSigningKeySymlink`·`ErrSigningKeyInvalid`를 제공하며, `internal/court/receipt_sign.go`와 함께 **Phase 1**에 포함합니다. 로컬 개인키 파일(`0600`+inode 검증, `{"key_id":"...","seed_base64":"..."}`)은 정규 `--unlock-holdout` `PROVEN_VALID` 영수증 발급 시에만 필요하고 `DEV_PASS`·`--scratch-trial-log`·CI 환경에서는 서명 키 없이 정상 실행(`UNCOUNTED_PASS`/비서명 개발 리포트)합니다.
  - **3계층 컴파일 내장 코드 버전 검증 ([D10](#resolved-design-decisions), 전 계층 소문자 64-char hex SHA-256 — `legacy (v1)` `"parangsae-court/sha256:"` 접두사 제거로 3계층 형식 통일)**:
    1. **`court_code_version` (전역 판정·회계 커널 해시)**:
       - *해시 대상*: `internal/forward/court_code_version.go`에 순수 소문자 64-char hex SHA-256으로 컴파일 내장(자기 파일 제외)합니다. 대상은 `courtSourceDirs`(`internal/{fixed,timeline,spec,ledger,event,runtime,eval,court,forward,storage/parquet}` — `internal/signal` 제외)와 `courtCommandDir`/`courtCommandPrefixes`(`cmd/parangsae/court*.go`, `court_strategy_dispatch.go` 포함)로 고정합니다.
       - *CLI 헬퍼 격리*: `court*.go`가 호출하는 공용 플래그 파싱 헬퍼(`parseFlagsOnly`/`flagExitCode`)는 `court_flags.go`에 유지하고, 전략 전용 사이징 헬퍼(`buyReserveHeadroomBps`·`sizeFiveSlotEntry`)는 `strategy_common.go`로 이관해 이벤트 전략 수정이 전역 커널 해시를 무효화하지 않도록 합니다.
       - *`code_version_test.go` 검증 전환*: `courtInputValidators`는 `internal/ingest/opendart`를 제거하고 `{"github.com/KimSeogyu/parangsae/internal/secrets": true}`로 교체하며 `rel == "cmd/parangsae/court_output.go"`에 한해 `"github.com/KimSeogyu/parangsae/internal/report": true`를 허용합니다. 식별자 검사는 `go/types` `info.Uses` 기반 패키지 스코프 객체 판별로 전환하고 `courtStrategyDispatchSymbols`(`{strategyRegistryEntries, strategyCodeVersions}`) 예외는 `court_strategy_dispatch.go`에만 한정합니다.
       - *테스트 전용 stdlib `go/types` 로더 규약 (`code_version_test.go` & `strategy_code_versions_test.go` 공용)*: `_test.go`에서 `context.WithTimeout(60s)`으로 `go list -export -json -deps ./cmd/parangsae`(`ReadBuildInfo()` `-race` 감지 시 동일 `-race` 전달)를 실행해 `go/importer.ForCompiler`로 주입하고, AST 본문 순회가 필요한 패키지(`cmd/parangsae`, `internal/signal`, 활성 Phase 3a 형제 패키지)만 소스에서 직접 파싱·타입체크합니다.
    2. **`strategy_code_sha256` (전략별 컴파일 내장 해시)**:
       - *디스크립터 타입·디스패치 함수*: `cmd/parangsae/court_strategy_dispatch.go`에 아래 `strategyDescriptor` 구조체와 `lookupStrategyByCLIKey(cliKey string) (strategyDescriptor, bool)`, `lookupStrategyByID(strategyID string) (strategyDescriptor, bool)`, `strategyCodeSHA256(strategyID string) (string, bool)`, `courtStrategyUsage() string`을 선언합니다(`CLIKey`는 `--strategy`·`courtStrategyUsage`·`wp6_court_help_test.go` 호환 유지, `StrategyID`는 영수증·`trials.jsonl`·`--sleeves-config`와 1:1 매핑, `RanksWholeStream == true` 시 `FactDisclosure` 포함 매니페스트 거부 유지; Phase 3a 전략은 `spec.CombineAssetSpecProviders(...)`를 명명 함수로 감싸 `AssetSpecProvider`에 등록해 익명 클로저 금지 준수):

         ```go
         type strategyDescriptor struct {
             CLIKey            string
             StrategyID        string
             AssetClass        spec.AssetClass
             BarInterval       string
             OnHold            bool
             RanksWholeStream  bool
             SelectsByFilings  bool
             Factory           func() runtime.Strategy
             ValidateManifest  func(forward.ManifestMeta) error
             ValidateDevStream func(forward.ManifestMeta, runtime.FactSource) error
             AssetSpecProvider func() (spec.AssetSpecProvider, error) // nil 시 Phase 1 기본 마진·리스크 규칙 사용
         }
         ```

       - *레지스트리 이관*: 기존 `court_catalog.go` 등록 데이터는 `cmd/parangsae/strategy_registry.go`(`var strategyRegistryEntries []strategyDescriptor`)로 이관하고, `court_streams.go`의 전략별 검증기(`requirePinnedUniverse`/`ingestPinnedStep`→`strategy_monthly_etf_validate.go`, `requireRegimeSeries`→`strategy_regime_switch.go`)는 `ValidateManifest`/`ValidateDevStream` 콜백으로 연결합니다.
       - *순수 데이터 테이블 규칙*: `strategy_registry.go`와 `strategy_code_versions.go` 두 파일 모두 함수 선언(`*ast.FuncDecl`)과 비-테이블 전역을 금지합니다.
       - *해시 입력 규약*: 각 전략의 `strategy_code_sha256`은 (a) `strategy_registry.go` 내 해당 전략 단일 디스크립터 엔트리의 주석 제거 `go/format.Node` 정규화 AST(`"entry\x00" + astBytes + "\x00"`, 타 전략 추가/수정에 불변) + (b) `filepath.ToSlash` 사전순 정렬된 명시적 도달 소스 파일 폐포(`cmd/parangsae/strategy_*.go` 및 사용 `internal/signal/*.go` 포함, 각 항목 `"<rel_path>\x00" + fileBytes + "\x00"`)의 소문자 64-char hex SHA-256으로 산출해 `strategy_code_versions.go`의 `strategyCodeVersions` 맵에 컴파일 내장합니다.
       - *`go/types` 타입-메서드셋 폐포 & 전단사 검증 (`strategy_code_versions_test.go`)*:
         - *양방향 1:1 전단사 및 유일성*: `strategyRegistryEntries` 내 모든 `CLIKey`와 `StrategyID`의 유일성(중복 금지)을 검증하고, `strategyRegistryEntries`의 `StrategyID` 집합과 `strategyCodeVersions` 맵 키 집합 간 양방향 1:1 일치(누락 키·미등록 잉여 키 금지)를 강제합니다.
         - *도달 폐포 수집*: 각 `strategyDescriptor`의 모든 함수형 필드(`Factory`·`ValidateManifest`·`ValidateDevStream`·`AssetSpecProvider`)에서 시작해 도달 가능한 함수·패키지 `var` 초기화식이 참조·생성하는 모든 구체 명명 타입 `T`/`*T`에 대해 `types.NewMethodSet(T)`·`types.NewMethodSet(*T)`의 전 메서드와 본문을 재귀 추적하고, `info.Uses`의 모든 패키지 스코프 `*types.Const`·`*types.TypeName` 선언 파일까지 수집(**Type-and-Method-Set Closure**, 별도 파일 인터페이스 구현·상수 선언 누락 방지)해 `court*.go` 외 `cmd/parangsae/*.go`·`internal/signal/*.go` 도달 파일 누락을 차단합니다.
         - *임포트 범위·무-함수 검증*: 공용 테이블 `strategy_registry.go`는 파일 전체 `f.Imports` 대신 각 전략 단일 엔트리 AST 및 도달 폐포 내 `go/types` 참조 심볼 중 **저장소 내부 패키지(`github.com/KimSeogyu/parangsae/...`)**(Go 표준 라이브러리 `sort`/`math`/`fmt`/`strings`/`encoding/json`/`time` 등은 허용)가 `courtSourceDirs ∪ {internal/signal} ∪ 해당 전략의 활성 AssetSpecProvider 형제 패키지` 범위 안인지 검증합니다(Phase 3a 형제 패키지 임포트 추가 시 기존 Phase 1–2 전략 오탐 방지). 도달한 비-테이블 소스 파일(`strategy_*.go`, `internal/signal/*.go`)은 `f.Imports`(blank import 포함) 전수 검사를 병행해 범위 밖 저장소 내부 패키지 임포트 시 실패시키며, 두 데이터 테이블 파일의 무-함수 규칙을 자동 검증합니다.
    3. **`asset_spec_code_sha256` (Phase 3a 형제 패키지 해시)**: Phase 3a의 `internal/tokenizedspec/{code_version.go,code_version_test.go}` 및 `internal/hlmargin/{code_version.go,code_version_test.go}`에 각 패키지의 정렬된 `"<rel_path>\x00" + fileBytes + "\x00"` 소문자 64-char hex SHA-256을 컴파일 내장합니다(`internal/spec` 밖 형제 패키지이므로 `filepath.WalkDir("internal/spec")`에 포함되지 않아 Phase 1–2 KRX/크립토 `PROVEN_VALID` 영수증 유효성 유지). `AssetSpecProvider.AssetSpecCodeSHA256()`은 활성 형제 패키지가 없으면 `""`을, 1개 이상이면 패키지 경로 오름차순으로 `"<pkg_path> <sha256>\n"`을 결합한 단일 소문자 64-char hex SHA-256을 반환합니다.
  - `--mode=live`에서 `--allow-unverified` 플래그를 제거합니다.

---

## Alternatives Considered

### Alternative A: 풀스택 일괄 구축 또는 코어+실거래 동시 구축

- **Pros**: 4개 자산군과 CEX·온체인 실거래 인프라를 단일 마일스톤 완성.
- **Cons**: `PROVEN_VALID` 알파 0건 상태에서 실거래·온체인 비용이 선행 투입되어 알파 검증 지연.
- **Reason for Rejection**: `Phase 0 → 1 → 2a → {2b, 3a} → 3b` Alpha-First 단계 배포 채택.

### Alternative B: 일반 EVM/Solana AMM·DEX 및 백드 ERC-20 토큰화 주식의 `v2` 포함

- **Pros**: 온체인 유동성 풀과 백드 ERC-20·SPL 현물 토큰화 주식을 `v2`부터 지원.
- **Cons**: 가스 소각·멤풀 논스 교체·다중 리오그·AMM 가격 충격·발행사 리베이스/상환이 별도 원장·재구성 계층 요구.
- **Reason for Rejection**: `v2`는 Hyperliquid L1 CLOB(가스 0, EIP-712 agent key)과 합성/CEX 토큰화 주식 Perp로 한정, 나머지는 `v3` 분리.

### Alternative C: `Int128` 스케일 `10^18`, 자산별 `ScaleExp`, 또는 전면 `math/big.Int`

- **Pros**: `big.Int` 무제한 정밀도, `10^18` EVM wei 무손실, `ScaleExp` 통화별 자릿수 제공.
- **Cons**: `big.Int`는 1.58억 팩트·`Court` 36회 GC 병목, `10^18`은 정수 상한 $\pm 1.7 \times 10^{20}$으로 $10^6$배 축소, `ScaleExp`는 합산 정규화 유발.
- **Reason for Rejection**: `Int128` 고정 스케일 `10^12`와 `RoundingDust` 채택.

### Alternative D: 자체 바이너리 프레임 또는 날짜 파티션 JSONL 저장소

- **Pros**: 자체 바이너리는 외부 의존성 0, 파티션 JSONL은 텍스트 검사 용이.
- **Cons**: 자체 바이너리는 DuckDB/SQL 변환 필요, JSONL은 1.58억 팩트 텍스트 파싱 CPU 병목.
- **Reason for Rejection**: `internal/storage/parquet` 리프 격리 순수 Go Parquet(`parquet-go v0.24.0`, PR 1a PoC [Item 3](#item-3-pr-1a--tier-034-순수-추가-기반-legacy-v1-무파괴-단위-테스트로-deadcode--test--통과)) + 내부/외부 `archcheck` 분리([D7](#resolved-design-decisions)) 채택.

### Alternative E: `legacy (v1)` `internal/ledger` 점진 패치 및 단일 평면 원장 유지

- **Pros**: 기존 단일통화 원장·테스트 유지로 단기 변경 축소.
- **Cons**: 통화·계좌·슬리브 키 부재, 동어반복 `VerifyMultiConservation`, `ConvertFX` 수수료의 `FeesByCurrency` 귀속 누락(`FXFlowByCurrency` 혼입), 12개 파일 KRX 폴백 누적.
- **Reason for Rejection**: Clean Break로 자산별 O(1) 복식부기 원장으로 교체해 폴백과 키 부재 일괄 제거.

### Alternative F: 슬리브 간 내부 네팅(Internal Cross) 및 `v2` 단일-`Realm` 전략 제한

- **Pros**: 내부 네팅은 수수료 절감, 단일-`Realm`은 Coordinator를 `v3`으로 연기.
- **Cons**: 내부 네팅은 이전가격 회계로 영수증 귀속 왜곡, 단일-`Realm`은 이종 거래소 현물-선물 헤지 배제.
- **Reason for Rejection**: 마진/파생 1:1 격리·KIS 현물 교차 차단([D6](#resolved-design-decisions)) + Phase 2b 단일 프로세스 Cross-Realm Coordinator([D9](#resolved-design-decisions)) 채택(SPOF는 `group.wal.jsonl`·`countdownCancelAll`/`scheduleCancel`·재기동 대사로 완화해 교차-프로세스 2PC·스플릿브레인 제거).

### Alternative G: Cross-Realm 장애 시 수동 개입 대기 또는 유예 없는 즉시 자동 청산

- **Pros**: 수동 대기는 미확정 오청산 방지, 즉시 청산은 방향성 노출 시간 최소화.
- **Cons**: 수동 대기는 야간 급변동 강제청산 위험, 유예 없는 청산은 일시 타임아웃마다 불필요 언와인드 비용 유발.
- **Reason for Rejection**: 즉시 진입 차단 + 유예(`60s`/`30s`) 후 확정 감소·초과분만 `ReduceOnly` 중립화 + 미확정 운영자 에스컬레이션 채택.

### Alternative H: `Court` `v2` 홀드아웃의 전역 단일 잠금 유지 또는 거래소+자산군 세분화

- **Pros**: 전역 잠금은 교차 자산 누수 차단, 거래소별 세분화는 거래소별 독립 홀드아웃 허용.
- **Cons**: 전역 잠금은 KRX 개봉이 크립토 봉쇄, 거래소별 세분화는 Binance↔Hyperliquid 동일 기초자산 다중검정 누수 허용.
- **Reason for Rejection**: `(AssetClass, DateRange)` 기간 교집합 분할 채택.

### Alternative I: 외부 KMS/HSM 서명 필수, 암호화 로컬 키, 또는 서명 생략 / `--allow-unverified` 유지

- **Pros**: KMS/HSM 키 추출 차단, 암호화 키 평문 노출 방지, 서명 생략 단순 구현.
- **Cons**: KMS/HSM은 대형 SDK·하드웨어 종속, 암호화 키는 무인 패스프레이즈 장벽, 서명 생략·`--allow-unverified`는 위조·우회 유발.
- **Reason for Rejection**: `internal/secrets` `0600`+inode 검증 로컬 Ed25519 키 + 내장 공개키(`court_pubkeys.json`) 검증 채택, `--allow-unverified` 제거.

### Alternative J: `Alpaca`/`IBKR`·6개 미러 유지, CLI 전용 모놀리스, 또는 2개 공개 패키지(`strategy`, `court`)

- **Pros**: 미러 유지는 기존 외부 호출 보존, CLI 전용은 최소 표면, 2개 공개 패키지는 외부 분리.
- **Cons**: 미사용 어댑터·미러는 `archcheck`/`deadcode` 부담 증가, CLI 전용은 외부 Go 모듈·`examples/` 단절.
- **Reason for Rejection**: 불필요 어댑터·`internal/sleeves`·6개 미러 삭제 + 경량 루트 파사드(`package parangsae`)와 `cmd/parangsae` `internal/*` 직접 조립 채택([D8](#resolved-design-decisions)).

### Alternative K: 온체인 실행을 `OrderBookProtocol` 주문 상태머신(`transitions_orderbook.json`)에 단일 병합

- **Pros**: 단일 주문 상태머신 유지.
- **Cons**: EIP-712 서명·논스·action-weight·HIP-3 `dex` 비대칭으로 170-셀을 228-셀로 비대화·WAL 밖 상태 누수.
- **Reason for Rejection**: `OrderBookProtocol`(KRX/CEX)과 `OnChainCLOBProtocol`(Hyperliquid L1) 분리 채택.

---

## Resolved Design Decisions

| 항목 | 질문 | 확정 결정 | 반영 위치 |
| :--- | :--- | :--- | :--- |
| **D1** | `Court` `v2` 홀드아웃 분할 | `(AssetClass, DateRange)` (`KRX_EQUITY`, `CRYPTO_SPOT_PERP`, `TOKENIZED_EQUITY`; `US_EQUITY`는 alpha 홀드아웃 해제 금지) | [§8.1](#81-trialsjsonl-체인-체크포인트-가드레일-commit-before-peek--홀드아웃-분할) |
| **D2** | 분봉 스트리밍 포맷 | 백테스트/`Court` 순수 Go Parquet(`Int128` 16 B) + 온라인/`ForensicReplay` 단조 `IngestSeq` 단일 통합 세그먼트 WAL | [§2.2](#22-순수-go-parquet-스트리밍-저장소-및-포렌식-로그-internalstorageparquet) |
| **D3** | Cross-Realm 반대 레그 장애 | 즉시 진입 차단 + 유예(`60s`/`30s`) 후 확정 감소·초과분 `ReduceOnly` 중립화, 미확정 운영자 에스컬레이션 | [§6.3](#63-cross-realm-risk-coordinator-phase-2b--전-구간-상관관계-봉투) |
| **D4** | Ed25519 서명 키 운영 | 연구 머신 로컬 평문 키(`0600`+inode 검증) + 바이너리 내장 공개키(`court_pubkeys.json`) | [§8.3](#83-ed25519-서명-영수증-규약-라이브-스펙-호환성--3계층-코드-버전) |
| **D5** | 이중 SDK 정리 후 표면 | 루트 경량 파사드(`package parangsae`, `"."`) + 나머지 `internal/*` 내부화 | [§1.1](#11-계층-경계-및-루트-공개-파사드-package-parangsae) |
| **D6** | 공유 계좌 반대 주문 | 마진/파생 1:1 격리, `MarginCashOnly` 현물(KIS)만 공유 + 교차 주문 사전 차단 + `SYSTEM` 슬리브 | [§4.1](#41-계좌-격리-정책-및-원가-추적-규칙) |
| **D7** | 외부 의존성 & Phase 1 원장 | `forbid_unsafe`/`forbid_reflect`/`.s`/`no_float` 내부 전용(외부 `CGO_ENABLED=0`+`no os/exec`); Phase 1 `GL Control` → Phase 2a `internal/execution` Subledger | [§2.2](#22-순수-go-parquet-스트리밍-저장소-및-포렌식-로그-internalstorageparquet), [§4](#4-복식부기-원장-gl-control--phase-2a-실거래-subledger-격리-정책-및-마진-엔진), [§7.2](#72-allowlist-archcheck-강화-internalarchcheck--specarchpolicyjson) |
| **D8** | 루트 파사드 vs `cmd` 경계 | 루트 `package parangsae`(`"."`)는 외부·`examples/` 래퍼 파사드(별칭 금지); `cmd/parangsae`는 `internal/*` 직접 조립 | [§1.1](#11-계층-경계-및-루트-공개-파사드-package-parangsae), [§1.2](#12-trust-tiers-의존성-그래프-및-모듈-권한-표) |
| **D9** | Phase 1–3b 영수증 보존 | Phase 1 stdlib Ed25519·순수 FSM(`ApplyTransition`) 포함, Phase 2a/2b `courtSourceDirs` 밖 확장, Phase 3a 형제 `internal/{tokenizedspec,hlmargin}` 분리 | [§3.2](#32-레지스트리-기본-스펙-수치-동적-krx-템플릿-라이브-대사-및-phase-3a-형제-확장-규칙), [§5.3](#53-듀얼-실행-프로토콜-클래스-정본-전이-매트릭스--시계-분리), [§6.1](#61-realm-os-격리-멀티-realm-자격증명-해석--실행-포트), [§6.3](#63-cross-realm-risk-coordinator-phase-2b--전-구간-상관관계-봉투), [§8.3](#83-ed25519-서명-영수증-규약-라이브-스펙-호환성--3계층-코드-버전), [Detailed Implementation Plan](#detailed-implementation-plan) |
| **D10** | P3 Top-1 & 코드 버전 | P3 `UnderlyingCode` 단위 O(1) 반사실 차감; `court_code_version` + `strategy_code_sha256` + `asset_spec_code_sha256` 3계층 분리 | [§3.2](#32-레지스트리-기본-스펙-수치-동적-krx-템플릿-라이브-대사-및-phase-3a-형제-확장-규칙), [§8.2](#82-p1p4-v2-보강-trialrequestverdict--다통화-평가-규약), [§8.3](#83-ed25519-서명-영수증-규약-라이브-스펙-호환성--3계층-코드-버전), [Risks & Mitigations](#risks--mitigations) |

---

## Non-Functional Requirements

- **Security & Privacy**:
  - API 키, Hyperliquid trade-only agent key(출금 0, 마스터 키 금지), Ed25519 서명 키는 `internal/secrets`(`0600`+심볼릭 링크 거부+`os.SameFile` inode 검증)로만 로드합니다.
  - `<realm-root>/` 디렉터리(`Realm`·Coordinator·`wal/`) `0700`, 내부 파일(`wal/*.jsonl`, `snapshot.json`, `*.lock`, `realm.sock`, `hedge_group.ref`) `0600`, `realm.sock` `SO_PEERCRED`/`LOCAL_PEERCRED` 동일 UID 검증.
  - 전 HTTP 클라이언트(`venuehttp`, `opendart`, `fchart`, `yahoo`)는 `venuehttp.RefuseRedirects`(`opendart/client.go:NewHTTPClient` TLS 1.2 `CipherSuites` 유지)를 강제합니다. 거래소 어댑터(`internal/venue/*`)는 추가로 `VenueSpec.AllowedEndpointsByEnv[env]` 허용목록을 강제하며, 데이터 수집기(`opendart`/`fchart`/`yahoo`)는 HTTPS 또는 테스트용 루프백(`venuehttp.IsLoopbackHost`) 베이스 URL만 허용합니다(`opendart/redact.go`·`venuehttp` 스크러빙·`ResolvedSet`/`LookupResult` 마스킹 `String()` 및 기동 시 계정·모드 교차 검증 병행).
- **Performance & Latency**:
  - **분봉 백테스트**: 1.58억 팩트(100종목×3년 1분봉) 단일·`maxParallelRuns` 스윕(`16,384`행 행그룹, 추정 `~40–60 MiB/실행`, 8코어 `maxParallelRuns = 8`, GC 0.5× 헤드룸) `HeapInuse <= 2 GiB`(OS RSS 병행), `unsafe.Sizeof(timeline.Fact{}) <= 144 B`, 스칼라 핫패스 `0 allocs/op`(`testing.AllocsPerRun`), 8코어 NVMe `Court` 36회 `<= 15m` Phase 1 실측.
  - **실거래 리듀서·WAL**: 논블로킹 리듀서(킬스위치·취소 우선 레인), `Flush + fsync`는 비-`"FACT"`·저빈도 시장 팩트(§6.2) 한정(분봉·L2 틱 `fsync` 0건). 매 `10,000`건(`64 MiB`/`24h`) 컴팩션으로 재기동 리플레이 `<= 1s`, 컴팩션 정지 `<= 200ms` Phase 2a 검증. 바 모드 100종목 1분봉 `~43 MiB/d`(`30d` `~1.3 GiB`, `20 GiB` 여유·`min_free_bytes = 1 GiB` 권장; L2 델타 `~16 GiB/d`, `30d` `500 GiB+`).
  - **품질 게이트**: `.golangci.yml`(파일 `<= 300 LOC`, 함수 `<= 60줄/40문장`, cyclop `<= 15`, gocognit `< 15`, arg `<= 4`, result `<= 3`), `scripts/verify.sh`(`filesize`: 프로덕션 `*.go <= 32 KiB`, 기타 `<= 512,000 B`; `deadcode -test ./...`), `internal/archcheck`, `scripts/check_go_comments.py`, CI `-race` + `govulncheck ./...`, 주간 `heavy-fuzz`.
- **Rollout & Rollback**:
  - **게이트 (`Phase 0 → 1 → 2a → {2b, 3a} → 3b`)**: Phase 1 첫 `PROVEN_VALID` 전 Phase 2a 잠금; Phase 2a 안정화 후 Phase 2b·3a 병렬; Phase 3b는 Phase 2b 완료 + Phase 3a `PROVEN_VALID` 충족 후 진입.
  - **컷오버·롤백**: 잔존 `legacy (v1)` KIS WAL/스냅샷 fail-closed 거부(자동 마이그레이션 금지, 미체결 0·대사·아카이브 후 신규 부트스트랩). 장애 시 `parangsae emergency-flatten --realm <env>/<venue>/<account> --reduce-only [--hedge-group-config <file>]`로 포지션 0 확인 후 복귀.

---

## Risks & Mitigations

| 리스크 | 영향 및 실패 시나리오 | 완화책 | 잔여 한계 |
| :--- | :--- | :--- | :--- |
| **로컬 평문 Ed25519 키 노출** | 라이브 호스트·동일 OS 계정 노출 시 영수증 위조 | 연구 머신 전용(`0600`+inode), 바이너리 `court_pubkeys.json`·`trial_log_checkpoint.json`만 `//go:embed`, `revoked_at != null` 전면 거부 | 연구 머신 침해 시 키 폐기 릴리스 전 위조 가능(`v3` KMS 보완) |
| **Cross-Realm 유예(`60s`/`30s`) 오청산** | 미확정 체결 중 반대 레그 청산으로 방향성 역전 | `group.wal.jsonl` 단일 영속화, 확정 감소·초과분만 `OrderLimit+TIFIOC` `ReduceOnly`, 중립화 `StateUnknownSubmit` 시 `CoordEscalated`, 미확정 진입 차단+경보 | 네트워크 분할 중 미확정 노출은 운영자 개입 전 잔존 |
| **Cross-Realm 단일 프로세스 SPOF** | OOM·패닉·재부팅 시 전 레그 감시·중립화 정지 | `SIGINT`/`SIGTERM` WAL 플러시, Binance `countdownCancelAll`·Hyperliquid `scheduleCancel`, `AlertSink`, Step 1→2→3 복원, 오프라인 `emergency-flatten --hedge-group-config` | 호스트 다운 중 중립화는 재기동·운영자 개입까지 지연 |
| **외부 허용목록·`parquet-go` 호환성** | 전이 의존성 취약점·`localImporter` 타입체크 충돌 | `go.mod` 핀닝 + 리프 격리 + 내부 전용 `forbid_unsafe`/`.s`/`no_float` + 외부 `CGO_ENABLED=0`/`no os/exec`([D7](#resolved-design-decisions)) + `govulncheck@v1.1.4` + PR 1a PoC 게이트 | PoC 충돌 시 PR 1b 전 핀닝 버전 재선정 필요 |
| **24/7 WAL 증가·`ENOSPC` 중단** | 회전 세그먼트 누적으로 `ENOSPC` fail-fast(종료코드 `1`) | 바/배리어 입도 기록, §6.2 컴팩션·`retention_days`(`30d`), `PRE_SUBMIT` 직전 `min_free_bytes`(`1 GiB`) 차단+경보 | `EIO`·외부 디스크 고갈 시 운영자 개입 필요 |
| **KIS·Binance 레이트리밋·WS 갭** | 429 백오프 중 취소 지연 또는 WS 단절 체결 유실 | 취소·킬스위치 전용 우선 토큰 버킷, Binance Spot 서명 WS API·Futures `listenKey` `30m` 갱신 + 재연결 갭 대사, L2 갭 시 재동기화 전 진입 차단 | 거래소 전면 장애 시 로컬 워치독·`countdownCancelAll` 외 청산 불가 |
| **1.58억 팩트 `Court` CPU/RAM 한계** | 36회 병렬 실행 시 `2 GiB` 초과·장시간 경과 | §2.2 월별 지연 오픈(`<= 13` fd)·분리 SHA-256·`fdCacheCap`·`maxParallelRuns`, 144 B `Fact`, `MutatingFactIterator`, 변이 전용 `RollingHash`, P3 O(1) 차감([D10](#resolved-design-decisions)) | Phase 1 실측 `> 15m` 시 행그룹(`32,768`) 또는 P1 스트라이드 조정 |
| **다전략 계좌 충돌·강제청산 전이** | One-Way 상계, KRX 가장매매, 타 슬리브 연쇄 청산 | 마진/파생 1:1 격리 + KIS `MarginCashOnly` 교차 사전 차단·슬리브 로트·`SYSTEM`([D6](#resolved-design-decisions)) | KIS 공유 종목 중복 시 반대 방향 후행 신호 차단 가능 |
| **Clean Break 회귀·대형 PR 1b** | `Int128`·패키지 대개편(Item 4–7) 중 KRX 회귀 | Phase 0 → PR 1a → PR 1b(Tier 0→1→2/3/4→5 커밋 스택; 중간 커밋은 변경 패키지 `go test`, PR 1b 최종 커밋에 전체 `./scripts/verify.sh go`), `math/big.Rat` 퍼즈 오라클·`legacy (v1)` KRX 베이스라인(체결가·수량·수수료·거래세·`rf=0` `FinalEquity`) `<= 1e-6` 대조 | 단일 대형 컷오버 PR의 리뷰 부담과 병합 충돌 누적 |

---

## Additional Resources

- O'Reilly 지식 베이스: *Designing Financial Data Architectures* (Ch.1, Ch.4, Ch.7), *Bitemporal Data* (Ch.9, Ch.12, Ch.15), *Central Counterparties* (Ch.6, Ch.9, Ch.10), *Collateral Management* (Ch.1, Ch.44), *Advances in Financial Machine Learning* (Ch.5, Ch.7, Ch.11–14), *Machine Learning for Trading 3e* (Ch.1, Ch.15–20), *Software Architecture: The Hard Parts* (Ch.15)
- 기준 저장소 핵심 문서(`docs/designs/` 기준 상대 경로; 이관 시 `TestRepoMarkdownLinksAndSourceAnchorsResolve` 검증): [AGENTS.md](../../AGENTS.md), [spec/arch/policy.json](../../spec/arch/policy.json), [scripts/verify.sh](../../scripts/verify.sh), [.golangci.yml](../../.golangci.yml)

---

## Future Improvements

- **`v3` 온체인 확장**: 일반 EVM/Solana AMM·DEX(가스 토큰 소각, 멤풀 논스 교체, 리오그 역분개) 및 백드 ERC-20·SPL 토큰화 주식(리베이스·상환).
- **`v3` 서명 키 고도화**: 로컬 평문 `0600` Ed25519 키에서 KMS/HSM(AWS KMS 또는 YubiKey PKCS#11) `ReceiptSigner` 확장.
- **`v3` 내부 네팅(옵션)**: 전략 수 증가 후 왕복 수수료 절감 검증 시 별도 `NettingBenefit` 회계와 함께 검토.

---

## Detailed Implementation Plan

모든 Phase와 하위 PR은 종료 시점에 `CGO_ENABLED=0 go build ./...` 및 `./scripts/verify.sh go`가 통과하는 빌드·테스트 가능 상태를 유지합니다.

### `v2` CLI 서브커맨드 플래그 및 종료코드 규약

| 서브커맨드 | 주요 플래그 (기본값) | 종료코드 |
| :--- | :--- | :--- |
| `parangsae collect` | KRX 일봉 전용(`--venue=KRX`, `--interval=1d` 고정). `--venue` (`KRX`), `--market-type` (`equity` / `etf`), `--symbols` (`<venue>:<market_type>:<native_symbol>:<board>`, `<native_symbol>:<board>`, 또는 `--market-map`/OpenDART/KIS로 보드 해석 시 기존 6자리 `<native_symbol>` 호환), `--asset-class` (`KRX_EQUITY`), `--from`, `--to` (`--out-dir != ""` 시 필수), `--interval` (`1d`), `--split` (`dev` / `holdout`), `--holdout-start`, `--holdout-end`, `--spec-dir` (`spec/markets`), `--cache-dir` (`./.parangsae_data/kr_events`), `--out-dir` (`""`), `--manifest-out` (`<out-dir>/manifest.json`), KRX 유지 플래그(`--kis`, `--fchart`, `--fetch-docs`, `--corp-actions`, `--detail-ty`, `--krx-raw-dir`, `--series-csv`, `--market-map`, `--report-name-regex`, `--event-window`, `--allow-missing-delisted`, `--timeout`, `--check-creds`) | `0` 성공, `1` 런타임/수집 오류, `2` 플래그/스펙 검증 실패 |
| `parangsae import` | `--source` (`csv` / `yahoo-csv` / `yahoo-fetch` / `binance-kline` / `binance-funding` / `binance-mark-index` / `fx-csv` / `universe-status-csv` / Phase 3a: `mark-index-csv` · `funding-csv`), `--asset-class` (필수), `--venue`, `--market-type` (`equity` / `etf` / `spot` / `perp`), `--board` (`KOSPI` / `KOSDAQ` / `ETF` / `SPOT` / `PERP` / `US`), `--symbol` (`<native_symbol>`), `--input`, `--index-input` (`--source=binance-mark-index` 시 `indexPriceKlines` CSV 필수), `--inputs-manifest <file>`, `--from`, `--to`, `--yahoo-base-url`, `--interval` (`1m` / `5m` / `15m` / `1h` / `1d`, 기본 `1d`), `--split` (`dev` / `holdout`, 기본 `dev`), `--holdout-start`, `--holdout-end`, `--spec-dir` (`spec/markets`), `--out-dir` (필수), `--manifest-out` (`<out-dir>/manifest.json`) | `0` 성공, `1` 파싱/무결성 오류, `2` 플래그 오류 |
| `parangsae export-jsonl` | `--manifest` (필수, `split == "dev"` 전용), `--from`, `--to`, `--out` (필수) | `0` 성공, `1` 읽기/쓰기 오류, `2` 플래그 오류 |
| `parangsae court` | `--track` (`alpha` / `beta_audit`, 기본 `alpha`), `--hypothesis` (`--track=alpha`·로그 기록 시 필수; 무로그 `beta_audit`은 생략 시 `--strategy` 키 폴백), `--strategy` (필수), `--asset-class` (필수), `--spec-dir` (`spec/markets`), `--dev-manifest` (필수), `--holdout-manifest` (`--unlock-holdout=true` 시 필수), `--holdout-start`, `--holdout-end`, `--prereg` (정규 `--track=alpha` 필수), `--prereg-sha256`, `--initial-capital <venue>:<account>:<asset>:<amount>` (필수, 반복 가능), `--realm-map <instrument_id>=<venue>:<account>` (다중 `Realm` 시 반복 가능), `--reporting-currency <asset>` (필수), `--eval-return-interval` (`1d` / `1h`, 기본 `1d`), `--liquidity-policy` (`auto` / `volume_cap` / `etf_lp`), `--max-participation-bps` (`1000`), `--benchmark` (`<venue>:<market_type>:<native_symbol>`), `--family-trials`, `--unlock-holdout` (`false`), `--scratch-trial-log <path>`, `--receipt-out`, `--dev-report-out`, `--report-html` | `0` `PROVEN_VALID`/`AUDIT_PASS`, `1` `REFUTED`/`AUDIT_FAIL`/오류, `2` 사전조건·플래그 거부, `3` `DEV_PASS`, `4` `UNCOUNTED_PASS` |
| `parangsae compare` | `--strategies` (필수), `--dev-manifest` (필수), `--asset-class` (필수), `--spec-dir` (`spec/markets`), `--track` (`beta_audit` / `alpha`, 기본 `beta_audit`), `--prereg`, `--scratch-trial-log <path>`, `--eval-return-interval` (`1d` / `1h`, 기본 `1d`), `--liquidity-policy` (`auto` / `volume_cap` / `etf_lp`), `--max-participation-bps` (`1000`), `--benchmark` (`<venue>:<market_type>:<native_symbol>`), `--initial-capital` (필수), `--realm-map <instrument_id>=<venue>:<account>` (다중 `Realm` 시 반복 가능), `--reporting-currency` (필수), `--report-html` | `0` 성공, `1` 오류, `2` 인자 오류 |
| `parangsae live` | `--mode` (`paper` / `live`, 기본 `paper`), `--confirm-live` (`false`), `--venue`, `--account` (`default`), `--strategy`, `--bar-interval` (`1d`), `--receipt`, `--trial-log <path>`, `--reporting-currency <asset>`, `--sleeves-config <file>` (Phase 2a), `--hedge-group-config <file>` (Phase 2b), `--dissolve` (`false`), `--universe` (쉼표 구분 `<venue>:<market_type>:<native_symbol>[:<board>]`), `--max-order-notional <asset>:<amount>` (단일 `MoneyLimit`), `--max-daily-loss <asset>:<amount>` (단일 `MoneyLimit`), `--max-slippage-bps` (`50`), `--cash-tolerance <asset>:<amount>` (`0`, 반복 가능), `--detail-ty`, `--poll-interval` (`15s`), `--poll-timeout` (`10s`), `--once` (`false`), `--bootstrap-from-broker` (`false`), `--reset-halt` (`false`), `--cache-dir` (`<realm-root>/<env>/<venue>/<account>/dart_docs`), `--spec-dir` (`spec/markets`), `--realm-root` (`./.parangsae_data/realms`) (`--allow-unverified` 제거) | `0` 정상 종료, `1` 런타임/킬스위치/Halt 종료, `2` 영수증·스펙·WAL·플래그 거부 |
| `parangsae emergency-flatten` | `--realm <env>/<venue>/<account>` (필수), `--market-type` (`BINANCE` 단독 `--force-venue-state` 또는 빈 `interned_instruments` 오프라인 청산 시 필수: `spot`/`perp`), `--hedge-group-config <file>` (`hedge_group.ref` 존재 시 오프라인 청산에 필수), `--realm-root` (`./.parangsae_data/realms`), `--spec-dir` (`spec/markets`), `--reduce-only` (`true`, `false` 거부), `--max-slippage-bps` (`50`), `--force-venue-state` (`false`, 오프라인 전용 WAL 손상 비상 우회), `--timeout` (`30s`) | `0` 전 대상 레그 포지션 0 확인, `1` 미청산 잔존/부분 API 불통/오류, `2` 인자 거부 |

- **주요 CLI 검증·배타 규약**:
  - `collect`: 비-KRX·`--interval != 1d` 종료코드 `2`(안내: `parangsae import`). `--out-dir != ""`(또는 `--series-csv`) 시 `--from`/`--to` 필수; `--out-dir == ""`에서 `--manifest-out` 단독 및 `--split=dev`+`--holdout-start`/`--holdout-end` 종료코드 `2`. `--split=holdout` 시 `--holdout-start`/`--holdout-end` 필수 및 `holdout_start <= from <= to <= holdout_end` 강제(하드코딩 `2024-12-31`·`--allow-holdout` 제거). `--kis`는 읽기 전용 `*kis.QuoteClient`(`LoadQuoteConfigFromStore`, `KIS_LIVE_APP_KEY`/`KIS_LIVE_APP_SECRET`, 계좌번호 불요), `--check-creds` `kis.CredentialStatus(store, env)`는 3필수(`app_key`, `app_secret`, `account_no`) + `prod_code`(`Optional`) 진단.
  - `import`:
    - *`--inputs-manifest` 배타*: `{"bar_interval": "1h", "inputs": [{"source","venue","market_type","board","symbol","input","index_input","interval","from","to","yahoo_base_url"}]}` 최상위 `"bar_interval"`(`"1m"|"5m"|"15m"|"1h"|"1d"`) 필수(바 소스 `interval` 생략 시 상속·불일치 종료 `2`, 비-바 소스 `""` 전용; `yahoo-fetch` `"from"`/`"to"`/`"yahoo_base_url"` 선택), 단건 플래그(`--source`/`--venue`/`--market-type`/`--board`/`--symbol`/`--input`/`--index-input`/`--interval`/`--from`/`--to`/`--yahoo-base-url`)와 상호 배타(종료 `2`).
    - *`--source` 제약*: `fx-csv`(`ts_utc,from_asset,to_asset,rate`)·`universe-status-csv`(`ts_utc,venue,market_type,board,native_symbol,status`)는 단건 식별 플래그(`--venue`/`--market-type`/`--board`/`--symbol`) 지정 시 종료 `2`, `ts_utc` RFC 3339 UTC/Unix ms·µs 허용(`SourceEvent = SourceAvailable = ts_utc`). `binance-funding`·Phase 3a `funding-csv`(`ts_utc,rate`)는 `--market-type=perp` 강제(종료 `2`). `binance-mark-index`는 `--input`(`markPriceKlines`)·`--index-input`/`"index_input"`(`indexPriceKlines`) 둘 다 필수(종료 `2`, `close`→`Mark`/`Index`, `open_time`→`SourceEvent`, `close_time`→`SourceAvailable`, 타임스탬프 불일치 종료 `1`). Phase 3a `mark-index-csv`(`ts_utc,mark,index,underlying_ref_close` — 비-토큰화 빈 문자열/`0` 허용)는 `MarkIndex` 슬롯 `0..2` 적재.
    - *증분 병합·경로 검증·홀드아웃*: `parquet.NewBucketWriter`에 `(FactKind, YYYY-MM)` 스필·k-way 병합 위임(`cmd` `no fs_write`). `import.go` 출력 경로 검증은 기본 `--manifest-out=<out-dir>/manifest.json` 부모-자식 관계를 허용하되 `research/prereg` 쓰기 금지 및 `--input`·`--index-input`·`--inputs-manifest`(내부 참조 입력 경로 포함)와의 입출력 겹침을 차단합니다(`VerifyOutputPaths` `checkSeparateFiles` 부모-자식 오탐 방지). 메타 불일치 종료 `2`, 기존 `instruments[].key` 불변·신규 `max(key)+1` append-only, 중복 `(CanonicalInstrumentID, FactKind, SourceAvailable, SourceEvent, FactDiscriminator)` 종료 `1`, `--split=holdout` 구간 `[holdout_start, holdout_end]` 밖 입력 행 종료 `1`.
  - `court` / `compare` / `export-jsonl`: `--initial-capital` 단축 `<asset>:<amount>`는 dev 단일 거래소 시 `DefaultRealm(EnvBacktest, venue, "default")` 바인딩(다중 거래소 단축·중복 `(venue, account, asset)`·중복 `instrument_id` `--realm-map`·`len(InitialCapital) > 1` 미매핑 거래 종목 종료 `2`). `--holdout-start`/`--holdout-end`는 `--holdout-manifest` 메타 일치 필수(불일치·dev 단독 종료 `2`). `export-jsonl`은 `split == "holdout"` 시 종료 `2`.
  - `live` / `emergency-flatten`:
    - *단일-`Realm` 단일 슬리브*: `--strategy <cli_key>`(`strategyDescriptor.CLIKey`, `--mode=live` 시 `descriptor.StrategyID == receipt.Payload.StrategyID` 일치). 단독 `BINANCE` `--universe` `spot`/`perp` 혼합 종료 `2`. `--mode=paper`는 `--account` 기본 `"default"`, `--reporting-currency` 기본 `VenueSpec.AccountBaseCurrency`, `--receipt`/`--max-order-notional`/`--max-daily-loss` 생략 허용(`--receipt` 없이 `--trial-log` 단독 금지). `--mode=live`는 `--receipt`·`--confirm-live=true`·`--max-order-notional`·`--max-daily-loss`·`--reporting-currency` 필수.
    - *KIS 멀티슬리브(`--sleeves-config`)*: `--strategy`/`--bar-interval`/`--receipt`/`--trial-log`/`--reporting-currency`/`--universe`/`--detail-ty`/`--max-order-notional`/`--max-daily-loss`·`--max-slippage-bps`/`--hedge-group-config` 동시 지정 종료 `2`(`--mode=live`는 `--confirm-live=true` 및 전 슬리브 `receipt_path` 필수).
    - *멀티-`Realm` 헤지(`--hedge-group-config`)*: `--strategy <cli_key>`·`--receipt`/`--confirm-live=true`(`--mode=live` 필수) 결합, `--venue`/`--account`/`--bar-interval`/`--reporting-currency`/`--universe`/`--max-order-notional`/`--max-daily-loss`/`--max-slippage-bps`·`--sleeves-config`/`--detail-ty`/`--cache-dir` 동시 지정 종료 `2`. `--dissolve`는 `--hedge-group-config` 전용(`--mode`와 `legs[].realm` `Env` 일치, 거래 플래그 동시 지정 종료 `2`).
    - `--bootstrap-from-broker=true`는 빈 `Realm` `reason_code="bootstrap"` 전용(기존 WAL/스냅샷 존재 시 거부). `emergency-flatten --force-venue-state=true`는 오프라인 WAL 손상 비상 우회 전용(실행 중 `realm.sock` 응답 시 종료 `2`).

### Target Files to Create / Modify / Delete

각 항목은 해당되는 변경 행(`Create`, `Modify`, `Delete` 순서)과 `Type / Scope`, `Proposed Changes` 스키마를 따릅니다.

#### Phase 0: 빌드 유지 `legacy (v1)` 선행 삭제 및 Allowlist 거버넌스 강화

*종료 시점에 빌드와 CI 녹색 상태를 즉시 유지합니다.*

##### Item 1. 단독 삭제 가능한 `legacy (v1)` 모듈·테스트·문서 앵커 정리

- **Modify**: `cmd/parangsae/main.go`, `cmd/parangsae/subcommand_help_test.go`, `cmd/parangsae/stray_arguments_test.go`, `broker/broker.go`, `broker/broker_test.go`, `cmd/parangsae/README.md`, `internal/broker/README.md`, `docs/brokers.md`, `AGENTS.md`, `README.md`, `CONTRIBUTING.md`
- **Delete**: `cmd/parangsae/forward.go`, `broker/alpaca.go`, `broker/ibkr.go`, 전체 디렉터리 삭제 3개 `legacy (v1)` 트리(`internal/sleeves/` [`README.md` 및 `f1pension`/`instrpcta`/`lftqvqm`/`regimedetector`, 75파일], `internal/broker/alpaca/` [16파일], `internal/broker/ibkr/` [25파일])
- **Type / Scope**: Legacy Forward Sleeves, Unused Broker Adapters & Markdown Anchor Sync
- **Proposed Changes**:
  - `regimedetector` 4-axis 수식은 §7.1 인라인 완료로 `f1pension`·`instrpcta`·`lftqvqm`·`regimedetector`·`Alpaca`·`IBKR` 삭제.
  - `cmd/parangsae/main.go` `forward` 라우팅 및 `{subcommand_help_test,stray_arguments_test}.go` `"forward"` 단언 제거; `broker/{broker,broker_test}.go` `Alpaca`/`IBKR` 정리(`TestBrokerFacadeAlpacaAndIBKREndToEnd`의 `broker.{OpenVenueWAL,NewGuardedExecutor}` 커버리지는 `SimBroker` 이관해 `deadcode -test ./...` 통과); Modify 목록의 6개 `.md`(`cmd/parangsae/README.md`, `internal/broker/README.md`, `docs/brokers.md`, `AGENTS.md`, `README.md`, `CONTRIBUTING.md`) 삭제 앵커 동기화 후 `TestRepoMarkdownLinksAndSourceAnchorsResolve`·`./scripts/verify.sh go` 통과.

##### Item 2. `internal/archcheck` 1차 가드레일 강화 및 Phase 0 호환 `policy.json` 갱신

- **Create**: `internal/archcheck/{clock_wall.go,policy_validate.go,typecheck_matchers.go,extdeps_net.go}` (`policy.go`·`typecheck_ctx.go`·`discover.go`의 `revive: file-length-limit [300]` 실효 코드 상한 준수를 위해 신규 스키마 검증·모듈 매칭을 `policy_validate.go`로, 확장 능력·홀드아웃 매처를 `typecheck_matchers.go`로, `extUsesNet` 소켓 판별·전이 전파를 `extdeps_net.go`로 분리)
- **Modify**: `spec/arch/policy.json`, `internal/archcheck/{check.go,policy.go,policy_keys.go,extdeps.go,extdeps_resolve.go,boundaries.go,typecheck_ctx.go,uses_checks.go,call_checks.go,alloc_checks.go,composite_checks.go,effects_tables.go,flow_checks.go,no_float.go,policy_comments.go,discover.go,archcheck_test.go,comments_test.go,extdeps_test.go,README.md}`, `scripts/check_go_comments.py`
- **Type / Scope**: Static Architecture Enforcer + Pre-Commit Comment Gate
- **Proposed Changes**:
  - **엔진 배선 & `legacy (v1)`/`v2` 병존**: `check.go`에 `checkExtDeps(in extDepsInput)`(`extDepsInput{repoRoot, modulePath, fset, units, policy}` — `argument-limit [4]` 준수), `.s` 위반 수집, `clock_wall.go` 연결; `policy_keys.go:rejectRepeatedPolicyKeys` 중첩 객체(`allowed_ext_importers`) 재귀 검사 확장. `policy.go`·`policy_validate.go`·`boundaries.go`(`net || market_net || exec_net`)·`typecheck_ctx.go`·`typecheck_matchers.go`·`uses_checks.go`·`call_checks.go`·`effects_tables.go`에 §7.2 스키마·매핑(`allowNetRead`/`allowNetWrite`, `read_rpc_post`, `local_ipc`, `allowedCausalZeroLits`, 루트 `"."`·3-세그먼트 최장 접두사, `impPath == bc.modulePath`) 추가(P0–PR 1a `legacy (v1)` `"net"`·`"live_order_submit"`·기존 `Violation.Rule` 병존).
  - **외부 의존·부동소수점·표준 스트림·루트 파사드**: `extdeps.go`/`extdeps_resolve.go`(`CgoEnabled = false`, 외부 허용목록 `os/exec`·`C`만 차단, `unsafe`·`reflect` 허용)를 `allowed_ext_modules` + `allowed_ext_importers`(`u.allFiles`; `checkUnitExtImports`는 `isStdlibImport(impPath) || impPath == in.modulePath || strings.HasPrefix(impPath, in.modulePath+"/")` 선제외)로 전환, `extdeps_net.go` `extUsesNet` 구현. `no_float.go` `parquet_io` 미호출 외부 인터페이스·필드 제외, `flow_checks.go` `interfaceFlowCheck` 도입(`os.Stdout`/`os.Stderr` 및 모듈 `"."` 봉인 인터페이스 예외).
  - **주석·OS 태그·탐색·`clock_wall.go`·테스트**: §7.2 `policy_comments.go`·`scripts/check_go_comments.py` 4곳 `//go:(build|embed)` 제한, P0 `scopeBModules` `".": true`(기존 9개 공개 패키지 PR 1a까지 유지) + `is_scope_b_path` 루트 `*.go` 패리티, `comments_test.go`(`scope_b_go_directive_in_doc_allowed` `wantOK: false`)·`extdeps_test.go`(테스트 `policy.json` `allowed_ext_modules`+`allowed_ext_importers` 주입 — `safeext`/`floatext`/`procext` 도달 보장) 갱신. `discover.go` 내부 `.s` 검출(`data/` 하위 `.go` 검출은 PR 1b Item 6 `.parangsae_data/` 이관과 동시 활성화), `allFiles`/`buildFiles` 분리 + 크로스-OS AST 가드(`archcheck_test.go` `_linux.go`/`_darwin.go` 테스트), `clock_wall.go`(§7.2 명명 `*types.Func`·읽기 전용 포인터 리시버·동일 패키지 불변 `var` 호환) 구현.
  - **P0 `policy.json` & `README.md`**: `internal/sleeves` 제거, `modules` `"."` 등록, `allowed_ext_modules: ["github.com/coder/websocket"]`, `allowed_ext_importers: {"internal/broker": ["github.com/coder/websocket"]}`, `no_clock_wall_modules: ["internal/fixed", "internal/timeline", "internal/instrument", "internal/ledger", "internal/engine"]`. `internal/archcheck/README.md` `policy_validate.go` 이동 앵커(`Policy.Validate`·`Policy.ModuleForPackage`) 갱신, `boundaries.go:isCausalTypeExpr` 제거. `internal/forward.{WriteFileAtomic,RemoveFile,SyncDir,AcquireFileLock,VerifyWritable}` `no fs_write` 검사는 PR 1b Item 6(`internal/venue/kis/token.go` 전환)에 활성화.

#### Phase 1: Research & `Court` `v2` (PR 1a 순수 추가 → PR 1b 단일 PR 코어 컷오버)

*매 PR 종료 시점에 빌드와 CI 녹색 상태를 유지합니다.*

##### Item 3. PR 1a — Tier 0/3/4 순수 추가 기반 (`legacy (v1)` 무파괴, 단위 테스트로 `deadcode -test ./...` 통과)

- **Create**: `internal/fixed/{int128.go,int128_test.go}`, `internal/timeline/{corp_action_kind.go,corp_action_kind_test.go}`, `internal/spec/{id.go,order_types.go,correlation.go,rules.go,instrument.go,venue.go,listing.go,registry.go,calendar_krx.go,calendar_krx_closures.go,calendar_nyse.go,calendar_24x7.go,krx_rules.go,spec_test.go}`, `spec/markets/{venues.json,instruments.json,listings.json}`, `internal/forward/receipt_signer.go`, `internal/forward/keys/{court_pubkeys.json,trial_log_checkpoint.json}`, `internal/secrets/{file_read.go,signing_key.go,token_cache.go}`, `internal/venue/venuehttp/{base_url.go,mode_host.go,scrub.go,transport.go,read_rpc.go,transport_test.go,scrub_test.go}`
- **Modify**: `spec/arch/policy.json`, `scripts/agy-guardrails-pre.sh`, `internal/archcheck/{archcheck_test.go,agent_guardrails_test.go}`, `internal/secrets/{secrets.go,secrets_test.go,README.md}`, `internal/execution/receipt_code_version.go`
- **Type / Scope**: Pure Additive Tier 0/3/4 Foundation (Zero Break to `legacy (v1)`)
- **Proposed Changes**:
  - `internal/fixed/int128.go`(`legacy (v1)` 공존 `Int128`·`SignedBps`·`RoundMode`·`BpsZero`/`BpsFull`/`MustBps`), `internal/timeline/corp_action_kind.go`(12종 `CorpActionKind` + `TextMarshaler`/`TextUnmarshaler`), `internal/spec`(§3.1–§3.2 공유 타입·`ValidateRunConfig`·`registry.go`[PR 1a `fixed.NewBps` 1반환, `.RT` 합성, `HaircutOrDefault`]·4캘린더·`krx_rules.go`[`ExRightsRequest`+KRX 5규칙]), `spec/markets/*.json` 추가.
  - `internal/forward/receipt_signer.go`, `internal/forward/keys/{court_pubkeys.json,trial_log_checkpoint.json}`(§8.1·§8.3), `internal/secrets/{file_read,signing_key,token_cache}.go`(stdlib `crypto/ed25519`, `DefaultSigningKeyPath`/`LoadReceiptSigningKey`, `300 LOC`; PR 1a는 3인자 `WriteFileAtomic` 전 `os.MkdirAll(..., 0o700)` 선행 → PR 1b 4인자 전환), `internal/venue/venuehttp`(§7.2 `ParseAllowedEndpoint`/`RequireAllowedEndpoint`/`URLForLog`/`IsLoopbackHost`/`staysOnServer`/`PostReadRPC`/`RefuseRedirects`) 추가.
  - `spec/arch/policy.json`(`internal/spec`·`internal/venue/venuehttp`·`internal/secrets`[`fs_write`, `internal/forward`], `read_rpc_post`, `no_clock_wall_modules`), `scripts/agy-guardrails-pre.sh` + `agent_guardrails_test.go`(`internal/forward/keys/*.json` `"ask"`), `archcheck_test.go`(`syscall_open_in_secrets`→`internal/fixed`), `internal/execution/receipt_code_version.go` 갱신(`deadcode -test ./...` 통과). **PR 1a 게이트**: `github.com/parquet-go/parquet-go v0.24.0` 전이 트리 `archcheck` PoC 통과.

##### Item 4. PR 1b — Tier 0 수치·이중시점 커널 (`internal/fixed`, `internal/timeline`)

- **Create**: `internal/timeline/{clock.go,fact_union.go}`
- **Modify**: `internal/fixed/{fixed.go,int128.go,decimal.go,json.go,fixed_test.go,json_plain_test.go,redteam_hardening_test.go}`, `internal/timeline/{timeline.go,future_mutation.go,json.go,timeline_test.go,future_mutation_test.go,book_test.go,redteam_hardening_test.go}`, `internal/spec/{venue.go,listing.go,registry.go,krx_rules.go,spec_test.go}`
- **Delete**: `internal/timeline/{clone.go,date.go}` (`timeline.Date` 및 유지 메서드 `Int`/`ISO`/`Compact`/`DaysSince`/`AddDays`/`Weekday`/`TimeUTC`/`Compare`/`Before`/`After`/`IsZero`/`Year`/`Month`/`Day`와 `ParseDate`/`MakeDate`는 `clock.go`로 이동 유지)
- **Type / Scope**: Tier 0 Fixed-Point (`Int128` `10^12`), Spec Call-Site Sync & Bitemporal Kernel
- **Proposed Changes**:
  - `internal/fixed`·`internal/spec`: `legacy (v1)` `int64` 래퍼 6종(`Price`..`Ratio`)·구 `MulDiv*`/`Checked*` 제거, `Scale = 1_000_000_000_000` `Int128`(§2.1, `NewBps(v) (Bps, error)`, `Checked*Int64`, `FuzzInt128MulDivMatchesBigRat`), `internal/spec/{listing,registry,krx_rules,spec_test}.go` 2반환 `NewBps` 및 `krx_rules.go` `BarHygiene`(11상수)·`CheckKRXBarHygiene`·`CheckKRXClosingAuctionLock` 추가.
  - `internal/timeline`: PR 1a `corp_action_kind.go` 재사용, §2.2·§5.1 144 B `timeline.Fact`(10비트 `Flags`, 25종 `FactKind`, `CorpActionPayload.Override` [`CILCostBasis`], `ControlMeta.CancelSticky`, 16종 `New*Fact`·`WithWarmup()`·`ControlMeta()`, `UniverseListed..Delisted`, `UnitKRW..UnitCOUNT`, `EquityPoint`, `FactKindPriority`+`FactDiscriminator`, `SealFact`, `BarPayload`/`SeriesPayload`/`ValidateSeriesPayload`, `HorizonWatermark`, `SealDerived[T]`).

##### Item 5. PR 1b — Tier 1 복식부기 원장(`GL Control`), 공시 파서, 시그널, 단일 리듀서

- **Create**: `internal/ledger/{coa.go,journal.go,physical_gl.go,margin_engine.go,margin_krx.go,margin_cex_perp.go,liquidation.go}`, `internal/event/codec/{codec.go,codec_test.go}` (fan-in 디코더·`DisclosureFamily` 전용 하위 패키지 — `internal/event` 모듈 소속, 부모 `internal/event` + 7개 공시 하위 패키지를 단방향 임포트해 Go 순환 의존 및 `clock_wall` 가변 전역 충돌 제거), `internal/signal/{operator.go,timeseries.go,cross_section.go,regime.go,canonical_spec.go,signal_test.go}`, `internal/runtime/{reducer.go,runner.go,intent.go,state.go,fsm.go,venue_mechanics.go,book_matcher.go,telemetry.go,runtime_test.go,testdata/transitions_orderbook.json,testdata/transitions_onchain_clob.json}`
- **Modify**: `internal/ledger/{corp_actions.go,corp_validate.go,interest.go,lots.go,split.go,spinoff.go,special_ca.go,ledger_test.go,short_test.go,special_ca_test.go,blackbox_verifier_test.go,oss_quant_regression_test.go,redteam_hardening_test.go,wp7_settle_test.go}`, `internal/event/{event.go,quarantine.go,parse.go,won.go}`, `internal/event/buyback/{buyback.go,buyback_test.go}`, `internal/event/contract/{contract.go,contract_test.go}`, `internal/event/governance/{governance.go,governance_test.go}`, `internal/event/mezzanine/{mezzanine.go,refix.go,mezzanine_test.go}`, `internal/event/ownership/{ownership.go,ownership_test.go}`, `internal/event/rights/{rights.go,allot.go,extract.go,price.go,price_side.go,rights_test.go,rights_form_test.go}`, `internal/event/tender/{tender.go,price.go,tables.go,quantity_cell.go,qty.go,summary.go,tables_result.go,condition.go,tender_test.go,tender_fuzz_test.go,golden_test.go,statutory_form_test.go}`
- **Delete**: `internal/ledger/{ledger.go,currency.go,derivatives.go,fx.go,verify.go,verify_multi.go,conservation_check.go,fills.go,fills_sell.go,fill_rollback.go,short.go,short_ca.go,currency_derivatives_test.go,fill_rollback_test.go}`
- **Type / Scope**: Tier 1 Double-Entry GL Control, Disclosure Migration, Signal & Unified Reducer
- **Proposed Changes**:
  - `internal/ledger`: §4.1–§4.3 `GL Control`(`NewGLControl` 4인자, `SetMinStalenessDuration`, 센티넬 9종, 슬리브별 `EntitlementSpecs`·`MarkQuote`·`FXLookup` 3단계, `LastInterestAccrualUs` 시드·`crossDeficitEncumbrance` 순차 흡수, `SettledOverride` 우회, `ApplyCorpAction` 12종[`CILCostBasis`·`spinoff.go`], KRX 공매도[`ShortLot.MaturityAvailUs`·`LastBorrowAccrualUs`·`BorrowPayable`], `ApplyFX`, 선형 Perp `margin_cex_perp.go` `IM`/`MM`·`MarginIsolated` [`deltaIM < 0`·`LockedCollateral == 0`], O(1) `|RoundingDust| <= 1 ULP`).
  - `internal/event`·`internal/event/codec`: 34개 파일(`rights_form_test.go`·`statutory_form_test.go` 포함) `Detail any`·`timeline.ClonePayload`·`KSTMarketCloseMicros`·`internal/pit`·`internal/instrument`·`int64` `fixed` 제거, §5.1 `DisclosureDetail`·`ParsedDisclosure.AvailableTs` `int64`·`StreamPayload()`·`rights/{allot,extract,rights}.go` `truncateDecimal12`·`mezzanine.go:buildNewSharesLabel()`·`tender/quantity_cell.go:pctToBps`(`classify_util.go` 무변경)·`codec` 6함수.
  - `internal/signal`·`internal/runtime`: §7.1 9종(`NewRegime4Axis` 4축·`ErrNonFiniteInput`)·`Snapshot()`/`Restore()`, §5.1–§5.3 리듀서(`RunConfig.{BarInterval,AssetSpecProvider}`, `FactWatermark`, `MarkSnapshot = ledger.MarkQuote`, `AppliedFillRecord.VenueOrderID`, `RecentlyTerminalOrders`, `LedgerPruneWatermarkUs`, `CancelSticky`, 20종 `ReasonCode`·10종 페이로드, Step 1 `ApplyInterest`/`ApplyBorrowFee`·`102`–`106` `lastMarks` 역스케일→Step 2a→마크 정렬→Step 2b→Step 3–5 `runtime.Run`, `canonical(ControlMutation)` `RollingHash`, `ApplyTransition` 170/228-셀, `VenueMechanics`, `WorkingOrders` 예약).

##### Item 6. PR 1b — Tier 3 Parquet 저장소, Tier 4 수집기·KIS 읽기 전용 클라이언트, Tier 2 `eval`/`forward`/`court`/`report`, `archcheck` 2차 전환

- **Create**: `internal/storage/parquet/{schema.go,manifest.go,writer.go,reader_kway.go,holdout_open.go,jsonl_export.go,parquet_test.go}`, `internal/venue/kis/{client_base.go,http_transient.go,quote_client.go,quote_config.go,market_data.go,adj_factor.go,token.go,transport.go,scrub.go,quote_client_test.go}` (실시간 현재가/세션 조회용 `quote.go`는 프로덕션 호출자가 생기는 Phase 2a Item 9에 신설해 PR 1b `deadcode -test ./...` 준수), `internal/ingest/opendart/cache_ops.go` (`WriteCacheFile`/`RemoveCacheFile`로 `cmd/parangsae/{collect_cache.go,collect_fetch.go,collect_bars.go}` 위임), `internal/ingest/binancevision/{kline.go,funding.go,mark_index.go}`, `internal/ingest/yahoo/yahoo.go`, `internal/ingest/csv/{csv.go,fx.go,universe_status.go}`, `internal/eval/dsr_hac.go`, `internal/forward/{fact_stream.go,court_code_version.go,receipt_schema.go,receipt_verify.go,receipt_verify_test.go,trial_log_v1.go,trial_log_v2.go,trial_log_v2_test.go,file_ops.go}`, `internal/court/receipt_sign.go`, `internal/report/{attribution.go,compare.go,compare_render.go,heatmap.go,heatmap_test.go,metrics.go,provenance.go,provenance_test.go,report.go,svg.go,template.go,artifact_write.go,report_test.go}` (루트 `report/` 12파일 이식 + Scope A `zero_comments` GoDoc 제거·`provenance_test.go` 순수 64-hex 갱신 + 신설 `artifact_write.go:{VerifyWritablePath,WriteArtifactFile}`로 `cmd/parangsae/court_output.go` 위임)
- **Modify**: `go.mod`, `go.sum`, `spec/arch/policy.json`, `internal/secrets/{token_cache.go,secrets_test.go}` (`forward.WriteFileAtomic` 4인자 시그니처 동기화), `internal/ingest/opendart/{client.go,redact.go,zip_text.go,corp.go,corp_parse.go,corp_actions.go,corp_actions_piic.go,amend.go,amend_chain.go,capital_reduction.go,opendart_test.go,realdata_golden_test.go}`, `internal/ingest/fchart/{fchart.go,bounds.go,fchart_test.go,fchart_fuzz_test.go,w2_window_test.go,wp5_fchart_test.go}`, `internal/ingest/series/{series.go,series_test.go}`, `internal/eval/{returns.go,stats.go,inference.go,stats_test.go}`, `internal/forward/{canonical.go,io.go,filelock.go,filelock_test.go,verify_writable.go,verify_writable_test.go,trial_chain.go,committed_trial_log_test.go,w2_holdout_result_test.go,wp6_trial_chain_test.go}`, `internal/court/{accounting.go,bar_symbols_test.go,beta_audit.go,beta_audit_metrics.go,beta_audit_test.go,beta_audit_zero_fills_test.go,book_mark_freshness_test.go,book_p1_test.go,book_right_mark_test.go,causality.go,code_version_test.go,court_test.go,dev_report.go,dev_report_test.go,edge.go,edge_outlier.go,holdout.go,holdout_error_status_test.go,holdout_markets.go,holdout_markets_test.go,holdout_precheck_test.go,holdout_rerun_error_test.go,holdout_result.go,holdout_unlock.go,hopeless_trial.go,hopeless_trial_test.go,judge.go,krx_etf_campaign_test.go,mutate.go,mutate_book.go,mutate_docs.go,output_paths.go,provenance.go,quarantine_receipt_test.go,redteam_hardening_test.go,stale_mark.go,track_liquidity_policy_test.go,trial_log_location.go,trial_log_location_test.go,types.go,unseen.go,w2_holdout_result_test.go,w2_rights_mark_test.go,wp6_dev_pass_test.go,wp6_holdout_seal_scope_test.go,wp6_p1_order_test.go,wp6_provenance_test.go,wp6_receipt_anchor_test.go,wp6_receipt_verify_test.go,wp6_stale_mark_test.go}`, `internal/archcheck/{boundaries.go,flow_checks.go,call_checks.go,effects_tables.go,typecheck_ctx.go,typecheck_matchers.go,uses_checks.go,alloc_checks.go,composite_checks.go,matchers.go,no_float.go,policy.go,policy_validate.go,policy_comments.go,clock_wall.go,archcheck_test.go,comments_test.go,extdeps_test.go,README.md}`, `scripts/check_go_comments.py`
- **Delete**: `internal/ingest/opendart/{financials.go,financials_parse.go,financials_test.go}` (호출자 0건·`internal/pit.FundamentalRecord` 제거; `(*Client).fetchJSONRaw`→`redact.go`, `isAllASCIIDigits`→`corp_parse.go` 이관), `internal/court/{dev_run.go,dev_run_test.go,receipt_verify.go,hash_core.go,hash_book.go,hash_docs.go,stream_hasher.go,b001_doc_hash_test.go,stream_digest_test.go,prefix_diff.go,prefix_diff_test.go}` (`dev_run*`는 `Verdict` 직접 노출로 대체; `receipt_verify.go`→`internal/forward`; `*timeline.Stream` 해싱·`*engine.RunResult` 비교 8종→`ManifestSHA256`·`PrefixRollingHash`), `internal/forward/{manifest.go,manifest_path.go,trial_config.go,holdout_result.go,ledger.go,ledger_test.go}` (`TrialRecordV1` 읽기→`trial_log_v1.go`; `holdoutDateRangesOverlap`·`TestWriteFileAtomicNoConcurrentRace`·`TestRecordTrialConcurrentGoroutines`·`TestRecordTrialConcurrentMultiProcess`·대형 행/절단 테일·`CanonicalJSONBytes` 중복 키 테스트→`trial_log_v2{,_test}.go` 이관)
- **Type / Scope**: Parquet Store + Tier 4 Ingest/KIS Read + Tier 2 Court `v2`/Forward/Eval/Report + Archcheck `v2` Cutover
- **Proposed Changes**:
  - **Parquet & 수집기**:
    - *Parquet*: `github.com/parquet-go/parquet-go v0.24.0` 핀닝(`coder/websocket` 정리 후 Phase 2a 재핀닝), §2.2·§8.2 `WriteDatasetStream`/`AppendAndMergeStream`/`NewBucketWriter`/`ExportJSONLFile`, `ErrManifestMetaMismatch`/`ErrDuplicateFact`, `NewMutableInternerFrom`, `16,384`행 행그룹, 13종 컬럼, 월별 지연 오픈·`fdCacheCap`·분리 SHA-256 캐시 구현.
    - *수집기*: `internal/ingest/{binancevision,yahoo,csv}` 7파서(`binancevision/mark_index.go` 이중 CSV 조인, `venuehttp.RefuseRedirects`, `opendart/{client.go,redact.go:95,zip_text.go:55}`·`fchart/{fchart.go,fchart_test.go:79}` `readBounded`→`venuehttp.ReadBounded(..., ErrResponseTooLarge)` 전환, Binance Vision 13/16자리 정규화). `fchart`는 `DailyFetchRequest`/`FetchDailyAdjustedReport`/`ParseFChartXMLReport`/`NormalizedRow`를 `spec.Board`·`[]timeline.BarPayload`·`fixed.Int128`·`spec.{KRXTickSize,IsOnKRXTickGrid}`로 전환. `opendart`는 `corp.go:{CorpActionEvent.CashPerShare,ResolveMarketFromFiling(corpCls, rm) (spec.Board, bool)}`, `corp_actions_piic.go:firstValidIssuePrice`(`Int128`/`Int128FromInt`), `corp_parse.go` 12자리 절사 `(fixed.Int128, bool)` → `computeFricRatio`(`CheckedAddInt64`, `ScaleInt128.Add(ratio)`+GCD+`RawToInt64()`)/`parsePiicCandidate`(GCD+`RawToInt64()`), `amend.go:RawDisclosure.{AvailableTs,EventTs} int64` + `KRXCalendar`/`KRXEOD1800OffsetMicros`, `amend_chain.go:41` `KRXCalendar.AddTradingDays`, `opendart_test.go:587` `pit.NewDisclosureIndex()` 제거 후 직접 `LinkAmendmentChains` 단언 전환, `corp_actions.go`/`capital_reduction.go` `KRXCalendar.{ExRightsDate,NextOrSameTradingDay}` 전환 후 `fetchJSONRaw`/`isAllASCIIDigits` 이관·`financials*.go` 3파일 삭제. `internal/ingest/series`는 `ParseDecimalMetric(raw) (fixed.Int128, error)`, `ParseCSV`/`LoadCSVFile` → `[]timeline.SeriesPayload`, `spec.CalendarByName("KRX").DayStartMicros(dt)` 전환.
  - **KIS 읽기 전용 (`internal/venue/kis`, Phase 1 `market_net` 10파일)**: `QuoteConfig.Registry *spec.Registry` 추가(`collect` 주입, 테스트 `collectEnv.kisBaseURL` `spec.NewRegistry` 등록), `LoadQuoteConfigFromStore`(`spec.EnvLive` 전용, `TestQuoteClientRefusesTheKISPaperServer`, 2필드 `KIS_LIVE_APP_KEY`/`KIS_LIVE_APP_SECRET`), `quote_config.go:CredentialStatus(store, env)`(필수 3필드 `app_key`·`app_secret`·`account_no`, 선택 `prod_code`), `quote_client.go` `FetchDailyDualOHLCV`·`FetchSymbolMeta`(`fetchInquirePrice`/`classifySymbolMarket`, `quote_client_test.go` 공개 2메서드 검증; `FetchCurrentPrice`/`FetchSessionQuote`는 Phase 2a `quote.go`), `SymbolMeta.Board`/`DualOHLCVRequest.Board` `spec.Board`, `adj_factor.go` `Int128.BigInt()`, `DualDailyBar`, `setHeaders(h http.Header, token, trID string)`, `token.go`(`venuehttp.PostReadRPC`·`internal/secrets.{ReadSecureFile,WriteTokenCacheFile}` 위임).
  - **`internal/forward` 파일 API & 체인**: `WriteFileAtomic(path, data, perm, dirPerm)`·`stageBeside(path, data, perm, dirPerm)`·`openLockedAppendFile(path, dirPerm)`·`VerifyWritable(path)`(1인자, 내부 `rehearseWriteInside`/`stageBeside(..., 0o600, 0o755)`)·`SyncDir(dir)`·`RemoveFile(path)`(`file_ops.go`)·`AcquireFileLock(path, dirPerm)`(`dirPerm`: `secrets`/`execution` `0o700`, `forward`/`parquet`/`opendart`[`client.go`·`corp.go` 4인자 동기화]/`report` `0o755`). `canonical.go` `CanonicalJSONBytes` 승격·`canonicalJSONEqual` 삭제, `io.go` `ErrHashMismatch` 유지·미사용 5종(`ErrDuplicateDate`, `ErrMissingHoldoutSHA`, `ErrPathOutsideRoot`, `ErrDuplicateSource`, `readJSONLLocked`) 삭제. `trial_chain.go`·`w2_holdout_result_test.go`·`wp6_trial_chain_test.go` `TrialsV1`/`TrialsV2`/`ResultsV2`(`trial_log_v1.go`·`trial_log_v2.go`, `ValidDevSRStrings`, `strategy_id`), §8.2–§8.3 `fact_stream.go`·`CourtCodeVersion`(64-hex)·`receipt_schema.go`·`receipt_verify.go`(5대 엄격 JSON 검증[`MaxReceiptBytes` 1 MiB, 깊이 64, `strings.EqualFold` 중복 키 거부, `DisallowUnknownFields()`, `io.EOF`], 빈 키링 생성 허용 + `Verify` fail-closed) 구현.
  - **`internal/{eval,court,report}` `v2`**: `eval`(`EVAL --> {TL, SPEC, FIX}`, `ReturnsFromCurve`/`EmpiricalSRVariance`/`ComputeHACDSR`/`FormatStatFloat`), `court`(§8.1–§8.3 `TrialRequest`/`Verdict`, P1–P4 `v2`, `mutate.go` `mutateFundamentalRecordValue` 제거, `mutate_docs.go` `any` `"MUTATED_DETAIL"` 폴백 제거 후 전 `event.DisclosureDetail` 구현[`tender.{OfferDoc,ResultDoc}`·`rights.RightsOfferingDoc`·`QuarantinedDisclosure` + `codec`, `contract.Doc.SalesRatioBps` `fixed.SignedBps`] 타입 변이 전환, `holdout_markets.go` `DisclosureInstrumentKeys`·`AssetClass`/다중 `Realm` 전환, `beta_audit` 미기록, `InitialCapitalReporting` $t_0$, `JudgedCostFloors`, `MarshalVerdictJSON` `json.MarshalIndent`, `provenance.go:anchorTrialRecord` `forward.ErrTrialChainBroken`, `w2_holdout_result_test.go`·`code_version_test.go` 갱신, `existingCanonicalTrialLog`/`checkRecordedHoldoutResult`/`ErrReceiptTrialLog` 제거), `report`(§8.3 `RunCompare`/`FormatCompareTable`/`ExtractBenchmarkCurve`/`RenderInternalHTML`/`WriteInternalHTMLFile`/`WriteCompareHTMLFile`/`VerifyWritablePath`/`WriteArtifactFile`).
  - **`archcheck` 2차 전환**: §7.2 `v2`(`no fs_write` 우회, `discover.go` `data/` `.go` 탐색 활성화, `fact_seal` `["internal/runtime"]`, `allowedCausalZeroLits`) 및 테스트 픽스처 이관: (a) `extdeps_test.go` `internal/broker`→`internal/venue/kis`, `strategy`→`internal/signal`; (b) `archcheck_test.go` `TestParsePolicyValidation` `"live_order_submit"`→`"holdout_read"`, `TestCleanConstructsPass` `internal/pit`→`internal/ledger`, `internal/engine`→`internal/forward`/`internal/runtime`, `TestPlantedViolationsAreCaught` 홀드아웃 20건→`internal/forward/stub.go`(`cap_holdout_mint`/`cap_holdout_read`)·`internal/ingest/bad.go` 34건(`effect_exec_net`)·`internal/engine/bad.go` 3건(`effect_market_net`/`internal/runtime/bad.go`)·`internal/broker/bad.go` 6건→`internal/venue/kis/bad.go`·`internal/pit/bad.go`→`internal/ledger/bad.go`, `testEngineStubSrc`→`internal/forward/stub.go`. `internal/archcheck/README.md` 앵커 및 `comments_test.go` **30개** `strategy/*`·`fixed/*` 케이스를 루트 `*.go`/`examples/`/`benchmarks/`로 이관.

##### Item 7. PR 1b — Tier 5 경량 공개 파사드, CLI 리서치 커맨드 전환 및 `legacy (v1)` 패키지 일괄 삭제

- **Create**: `parangsae.go`, `facade_signal.go`, `facade_court.go`, `facade_test.go`, `cmd/parangsae/{export_jsonl.go,court_strategy_dispatch.go,strategy_registry.go,strategy_code_versions.go,strategy_code_versions_test.go,strategy_crypto_funding_carry.go,strategy_tender_state.go,strategy_regime_switch.go,strategy_residual_mom.go,strategy_dividend_carry.go,strategy_cb_refix.go,strategy_monthly_etf_validate.go}` (`.golangci.yml` `300 LOC` 준수 전략 분할 파일 포함), `examples/crypto_funding_carry/main.go`
- **Modify**: `cmd/parangsae/{main.go,collect.go,collect_barfetch.go,collect_bars.go,collect_cache.go,collect_config.go,collect_fetch.go,collect_filings.go,collect_gates.go,collect_market.go,collect_selection.go,collect_stream.go,compare.go,court.go,court_flags.go,court_output.go,court_streams.go,court_trial_log.go,import.go,live.go,reconcile.go,reconcile_crosscheck.go,reconcile_csv.go,reconcile_dedup.go,reconcile_kis.go,reconcile_kisfactor.go,reconcile_market.go,reconcile_records.go,reconcile_split.go,report_cli.go,strategy_common.go,strategy_etf.go,strategy_events.go,strategy_events_misc.go,strategy_filings.go,strategy_history.go,strategy_monthly_etf.go,strategy_monthly_etf_history.go,strategy_monthly_etf_rules.go,strategy_monthly_etf_universe.go,strategy_pair.go,strategy_rebalance.go,strategy_rights.go,strategy_tender.go}`, 리서치/수집/검증 테스트 78개(`cmd/parangsae/{blackbox_verifier,buyback_disposal_exit,compare_single_run,court_dev_report,court_holdout_universe,court_preflight,court_tearsheet_single_run,court_unlock_receipt_path,event_window_delisting,import_binance_market,import_interval,main,main_testmain,oracle_etf_liquidity,oracle_etf_tick,oss_quant_regression,output_path_collision,parsers_strats_redteam,readme_flag_anchor,rights_holiday_amendment,strategies,stray_arguments,stream_book,stream_crypto_session_date,stream_quarantine,subcommand_help,track_liquidity_policy,trial_log_location,w2_bars_end_mid_window,w2_collect_after_delisting,w2_collect_fractional_split,w2_collect_selection,w2_court_quarantine_log,w2_event_window,w2_fchart_cache_record,w2_fchart_window,w2_reconcile_tier2_etf,w2_split_cash_in_lieu,w2_split_factor_crosscheck,w2_symbol_market,w2_tender_threshold,w2_trial_log_symlink,w2etf_causality,w2etf_engine,w2etf_helpers,w2etf_prereg,w2etf_reconcile,w2etf_rules,w2etf_signal,wave1c_cli,wp11_bench_fixture,wp11_data_audit,wp11_oracle_cases,wp11_oracle_synthetic,wp11_oracle,wp11_realdata,wp4_b1,wp4_f1,wp4_f9,wp5_cache,wp5_helpers,wp5_partial_session,wp5_reconcile,wp5_survivorship,wp5_universe,wp6_court_help,wp6_dev_pass_exit,wp6_participation_default,wp6_strategy_params,wp6_trial_log_canonical,wp9_f4_alloc,wp9_f4_vol_oracle,wp9_fixtures,wp9_s11_universe_provenance,wp9_s1_dividend_calendar,wp9_s6_disclosure_freshness,wp9_s9_regime_series,zero_fill_audit}_test.go`), `cmd/parangsae/testdata/realdata_manifest.json`, `examples/{examples_test.go,etf_rebalance/main.go,sma_crossover/main.go,split_and_dividend/main.go}`, `benchmarks/{bench.go,streams.go,engine_bench_test.go}`
- **Delete**: `cmd/parangsae/{stream_io.go,court_catalog.go}`, `examples/split_and_dividend/sample.jsonl` (`legacy (v1)` `10^8` JSONL 삭제 후 인메모리 팩트 생성자로 전환), `legacy (v1)` `cmd/parangsae/{live_adapter.go,live_adapter_decide.go,live_adapter_dispatch.go,live_adapter_holdings.go,live_adapter_monthly.go,live_adapter_snapshot.go,live_adapter_strategy.go,live_applied_fills.go,live_awaited_documents.go,live_bootstrap.go,live_cancel.go,live_clients.go,live_dispatch.go,live_entry_plan.go,live_filings.go,live_fill_costs.go,live_fills.go,live_flags.go,live_list.go,live_order_context.go,live_poll.go,live_poll_cycle.go,live_relink.go,live_revision.go,live_runner.go,live_session.go,live_sim.go,live_sim_distribution_book.go,live_sim_distributions.go,live_snapshot.go,live_snapshot_decode.go,live_snapshot_filings.go,live_startup.go,live_state.go,live_tender.go,live_tender_follow.go,live_unknown.go}`, `legacy (v1)` 라이브 테스트 58개(`cmd/parangsae/{live_adapter_limit,live_adapter,live_entry_target_durability,live_env,live_filing_date,live_late_booked_fill,live_receipt_anchor,live_receipt_coverage,live_redteam,live_sim_distribution_ledger,live_sim_distribution_refusal,live_sim_distribution,live_sim_helpers,live_sim_holdings,live_sim_limit,live_sim_recovery,live_sim,live_sim_unattended,live_sim_venue,live_sync_gate,live_test_host,w2_live_adapter_ledger,w2_live_awaited_document,w2_live_awaited_lineage,w2_live_cancel_token_outage,w2_live_declared_date,w2_live_dispatch_budget,w2_live_document_retry,w2_live_fill_apply,w2_live_first_list,w2_live_helpers,w2_live_quarantine,w2_live_relinked_filing,w2_live_tender_lineage,w2_live_unlinked_withdrawal,w2_live_unread_revision,w2etf_live,wp6_live_gate_provenance,wp8a_isolation,wp8a_live_creds,wp8b_adapter_bars,wp8b_adapter_helpers,wp8b_helpers,wp8b_l11,wp8b_l12,wp8b_l13,wp8b_l1,wp8b_l3,wp8b_l4,wp8b_l5,wp8b_l6,wp8b_l7,wp8b_l8,wp8b_s3,wp8b_session,wp8b_stageb_helpers,wp8b_stageb_snapshot,wp8b_t1}_test.go`), `data/{bar_interval,bar_interval_test,binance,binance_funding,binance_interval_test,binance_market_test,book,book_csv,book_input_limit_test,book_l2,book_test,corp_action_kinds_test,csv,data_test,decimal,decimal_rounding_test,first_date_and_funding_fill_test,intraday_fill_test,krx_symbol_export_test,market_local_time_test,parse,stream,stream_load_test,timestamp,yahoo}.go`, 전체 디렉터리 삭제 14개 패키지(`fixed/` [2], `timeline/` [4], `instrument/` [3], `engine/` [7], `court/` [3], `broker/` [Phase 0 이후 잔여 4], `report/` [12], `strategy/` [11], `internal/instrument/` [16], `internal/engine/` [55], `internal/streamjsonl/` [18], `internal/pit/` [11], `internal/broker/` [Phase 0 이후 잔여 96], `internal/execution/` [41])
- **Type / Scope**: Tier 5 Thin Facade, CLI Composition Root & `legacy (v1)` Removal (Single PR Cutover)
- **Proposed Changes**:
  - 루트 `package parangsae`(§1.1 공개 API 일체) 구현 및 `examples/`(`split_and_dividend`·`examples_test.go`)·`benchmarks/` 전환.
  - `cmd/parangsae`: `main.go` `export-jsonl` 라우팅, CLI 표 플래그(`--initial-capital`·`--realm-map`은 `readme_flag_anchor_test.go` 정규식 호환을 위해 `court_flags.go` 커스텀 `flag.Value` + `fs.Var(&cf.<field>, ...)` 등록, 기본 경로 `./.parangsae_data/...`). `collect`는 `collectOptions.streamOut` 제거, `decodeMarketMapEntry`/`loadMarketMapFile` `collect_config.go`→`collect_market.go` 이관(`300 LOC`), `cs.opt.outDir`→`cs.opt.cacheDir` 이관, `writeCollectStream`→`parquet.NewBucketWriter(..., appendMode: false)`, `collect_{filings,gates,stream}.go`→`internal/event/codec.DisclosureFamily`, `reconcile_split.go` `CheckedMulInt64`, `court_trial_log.go` 불투명 `TrialLog`, `no fs_write` 위임(`court_output.go`→`internal/report`, `collect_{cache,fetch,bars}.go`→`internal/ingest/opendart`), `collect_{fetch,barfetch,market,stream}.go`→`*kis.QuoteClient`(`LoadQuoteConfigFromStore`, `spec.EnvLive`, `wp5_*`/`w2_*` 픽스처 `KIS_LIVE_*`).
  - **20개 전략 이관 & Phase 1 크립토 전략**: `court_strategy_dispatch.go`(§8.3 `strategyDescriptor`·`courtStrategyUsage`), 공용 플래그 헬퍼 `court_*.go` 유지, `buyReserveHeadroomBps`·`sizeFiveSlotEntry` `strategy_common.go` 이관. 기존 20개 전략(`cmd/parangsae/strategy_*.go`, `Checked*Int64`·직접 `fixed.Int128` 비교[`ScaleExp`/`rescaleMetricToExp`/`latestSeriesScaled` 제거], `strategy_etf.go` `timeline.Unit*`)을 `strategy_common.go` 상태 버퍼(`latestSeries`, `activeDisclosures`, 거래일)·`OnFact`/`OnWarmupFact`·`OnDecision`·`CanonicalSpec()`·`Snapshot()`/`Restore()`로 이관. `strategy_crypto_funding_carry.go`(`internal/signal.NewFundingCarry` `BTC`+`ETH` Spot+Perp 캐리, P3 `underlyingCount >= 2`) 신설 + `strategy_registry.go`·`strategy_code_versions.go`·`strategy_code_versions_test.go` 등록.
  - **테스트·스텁·팩토리 수명**: `report_cli.go:runCourtCLI`가 `court.go:judgedCourtRun.close()`를 `defer` 호출해 `writeCourtTearsheetHTML`(`report.ExtractBenchmarkCurve`) 이후 `FactIteratorFactory.Close()` 실행 보장. 테스트 정리: (a) `oss_quant_regression_test.go`·`parsers_strats_redteam_test.go`에서 `opendart.{FetchFinancials,ParseFinancialRows,ParseDividendRows}` 제거, `TestOSSKISAdjFlagPolarityAPBKCodesPaginationAndT2Cash`는 PR 1b에서 `kis.NewQuoteClient` `FetchDailyDualOHLCV`만 유지(`SubmitOrder`/`FetchAccountState`/`CancelOrder`/`isKISSupportedOrder`는 Phase 2a Item 9 `kis_test.go`·`live_test.go` 이관); (b) `TestR2_01_ParsedDisclosureDeepCloneInTimeline`을 불변 `Fact`/`DisclosureDetail` 검증으로 재작성; (c) `main_test.go` 레거시 `liveRunner`/`wp8b*` 제거 및 `TestBuildCredReportRedactsSecretsAndWarnsOnWideMode` `KISPaper`/`KISLive` 길이 단언 `3 -> 4`(`prod_code` Optional) 갱신. `wp6_court_help_test.go`는 `strategy_registry.go` `CLIKey` 테이블 검사 전환. `live.go`는 `flag.NewFlagSet("live", flag.ContinueOnError)` + `parseFlagsOnly` 스텁(`--help` `"Usage of live"` 종료 `0`, 실실행·잔여 인자 종료 `2`), `subcommand_help_test.go`(`TestCourtWritesTheReportOfARefutedRun` 손실 픽스처·높은 테스트 RF로 `REFUTED` 유도; `export-jsonl` 도움말 추가)·`stray_arguments_test.go`(`parseLiveFlags` 및 `--idle-rate-bps`/`--format`/`--output`/`--market` 제거, `collect` 불리언 `--allow-holdout`→`--kis`/`--fchart`, `export-jsonl`·`live` 스텁 반영) 갱신. Item 13 PR 1b 파일 동시 반영.

#### Phase 2a: 단일-`Realm` 실거래 승격 — `Realm`, `WAL-First`, KIS/Binance 실거래

*Phase 1 첫 `PROVEN_VALID` 확보 후 착수하며 `courtSourceDirs` 무변경으로 Phase 1 영수증 유효성을 유지합니다.*

##### Item 8. `internal/secrets` 라이브 키 분리 및 `internal/execution` 실행 셸 구축

- **Create**: `internal/secrets/redact.go` (`LookupResult`/`ResolvedSet`/`VenueCreds` 마스킹 `String()`/`GoString()` 및 멀티-`Realm` `ResolveVenueCreds(realm, marketType)` 헬퍼를 분리), `internal/execution/{realm.go,peercred_linux.go,peercred_darwin.go,diskfree_linux.go,diskfree_darwin.go,framed_log.go,forensic_reader.go,reducer_live.go,mtm_killswitch.go,sleeve_subledger.go,sleeve_guard.go,spec_reconcile.go,emergency_flatten.go,wal.go,wal_replay.go,reconcile.go,ports.go,state.go,execution_test.go}` (`diskfree_{linux,darwin}.go`는 stdlib `syscall.Statfs`로 `min_free_bytes` 검사)
- **Modify**: `go.mod`, `go.sum`, `spec/arch/policy.json` (Phase 2a 모듈 `internal/execution`, `local_ipc`, `internal/secrets` `allowed_dependencies`에 `"internal/spec"` 추가, `golang.org/x/sys v0.30.0` direct 승격 및 `allowed_ext_importers["internal/execution"]` 등록), `internal/secrets/{sets.go,secrets_test.go}`
- **Type / Scope**: Tier 3 Live Credentials & Execution Shell (Outside `courtSourceDirs`)
- **Proposed Changes**:
  - `internal/secrets`: §6.1 `ResolveVenueCreds(realm spec.Realm, marketType spec.MarketType) (VenueCreds, error)` 및 마스킹 `String()`/`GoString()` 구현.
  - `internal/execution` (`internal/runtime.ApplyTransition` 170-셀 호출):
    - *포트·WAL·컴팩션*: §6.1–§6.2 `VenuePorts`/`PortFactory`(`SubmitOrderReq.MarkPrice`, `EmergencyFlattenRequest.AssetSpecProvider`, `FinalWALSeq`/`runtime.Hash32`), `RunLiveSingleRealm`(`BINANCE` 혼합 거부)/`RunLiveMultiSleeve`/`RunEmergencyFlatten`(오프라인 Step 2 no-op `Strategy`, Step 3 `OrderUnknown` 승격, KIS 직렬화), 불법 WAL 격리, 12종 `"LEDGER_EVENT"`, 3분기 `IntentCancel`, `CancelSticky` 재시도, `PositionRiskRule` 전 종결/Step 2 후 `FactExternalOrderSubmitted` 재평가, `OpenForensic`, 컴팩션(`C0`→`C1`→`C2`).
    - *복구·검증*: §3.2 `ReconcileLiveSpecs`, §6.2 Step 1→2→3(`LedgerPruneWatermarkUs` 복원, KIS `VenueOrderID` 제외 필터, 다중 `Fills` 후 `CancelDispatched`, `QueryDowntimeLedgerEvents` 11종, 포지션 0-오차, `FactWatermark` `BackfillRange`), §8.3 `VerifyReceipt`·온라인 스펙/자본 상한(`max_s(judgedTopMaxNotional)`), MTM 킬스위치.
    - *KIS 멀티슬리브*: §4.3 `SleeveTransferClearing`·`CILCostBasis`·인적분할(Spinoff) 연동·`"baseline_cashflow_adjust"`·`oldQty_SYSTEM > 0`, §6.1 `--sleeves-config`(`sleeves["SYSTEM"]`, 계좌 단위 `"LEDGER_EVENT"` 3종 배분), `<VenueEventID>:<SleeveID>`, `SleeveGuard`·`PendingDispatchQueue`(Rule 1 호라이즌 동기화 스킵 + Rule 4 §4.2 재검증), `ReplayMultiSleeveForensic`.

##### Item 9. `internal/venue/{kis,binance}` 실거래 어댑터, `opendart` 라이브 피드 & `cmd/parangsae/{live,emergency_flatten}`

- **Create**: `internal/venue/kis/{account.go,ccld_aggregate.go,ccld_finalize.go,ccld_query.go,orders.go,quote.go,trading_config.go,trading_transport.go,kis_test.go}`, `internal/venue/binance/{account.go,auth.go,config.go,creds.go,depth_parse.go,order_fills.go,order_map.go,order_validate.go,orders.go,quote_client.go,scrub.go,transport.go,unattributed.go,ws_config.go,ws_depth.go,ws_feed.go,ws_parse.go,ws_session.go,orders_test.go}`, `internal/ingest/opendart/{live_feed.go,live_feed_test.go}`, `cmd/parangsae/{live_flags.go,live_ports.go,emergency_flatten.go,live_test.go}`
- **Modify**: `go.mod`, `go.sum`, `spec/arch/policy.json`, `internal/venue/kis/{client_base.go,scrub.go}`, `cmd/parangsae/{live.go,main.go,subcommand_help_test.go,stray_arguments_test.go}`
- **Type / Scope**: Tier 4 Live Venue Adapters, Live OpenDART Feed & Live CLI Commands
- **Proposed Changes**:
  - `spec/arch/policy.json`: `github.com/coder/websocket v1.8.17` 재핀닝 + `allowed_ext_importers["internal/venue/binance"]`, `internal/venue/kis`(`exec_net`·`internal/execution`), `internal/ingest`(`internal/execution`), `internal/venue/binance` 등록.
  - `internal/venue/kis` & `opendart/live_feed.go`: `quote.go`(`FetchCurrentPrice`/`FetchSessionQuote`; `FetchSymbolMeta`는 PR 1b `quote_client.go`), `client_base.go`/`scrub.go` 계좌 마스킹, `ResolveVenueCreds`, 취소 우선 레이트리미터, `ClientOrderID ↔ "<KRX_FWDG_ORD_ORGNO>:<ODNO>"`·`INQR_STRT_DT`·`ReconcileLiveSpecs`·`CausalHorizon`·미귀속 대사(`>= 2` fail-closed)·D+2 스냅샷 기반 `"settlement_matured"` 합성 및 `EnvLive` 기간별 내역 TR(`TTTC8001R`/`CTRP6548R`)·`EnvPaper` fail-closed 대사·권리락일 미플래그 `FactCorpAction`. `live_feed.go`는 `SelectsByFilings` 실시간 폴링·`CacheDir`·정정 체인·`FactDisclosure` 다중화.
  - `internal/venue/binance`: 삭제 `internal/broker/binance` 이력을 `v2`(`OrderBookProtocol`·`Int128`·`InstrumentID`·`ResolveVenueCreds`) 이식, 취소 우선 레이트리미터, Spot 서명 WS API `userDataStream.subscribe`(`wss://ws-api.binance.com:443/ws-api/v3`, 로컬 워치독+IOC), USD-M Futures `listenKey` `30m` 갱신 + `countdownCancelAll`(`ScheduleCancelPort`), WS 갭 대사, L2 갭 재동기화, `BNB` 수수료·`exchangeInfo` 대사.
  - `cmd/parangsae/{live,live_flags,live_ports,emergency_flatten}.go`: `300 LOC` 분리, 플래그·상호 배타, `ExpectedCodeVersions`, `RunEmergencyFlatten` 위임 및 회귀 테스트.

#### Phase 2b: 범용 멀티-`Realm` 헤지 & Cross-Realm Risk Coordinator

*Phase 2a 안정화 후 착수해 Binance 현물+USD-M Perp 펀딩비 캐리 실거래 승격을 지원하며 Phase 3a Hyperliquid에 비종속으로 진행합니다.*

##### Item 10. `internal/execution` Cross-Realm Risk Coordinator 및 `--hedge-group-config` 멀티-`Realm` 프로세스

- **Create**: `internal/execution/{cross_realm_coordinator.go,cross_realm_coordinator_test.go}`
- **Modify**: `internal/execution/{realm.go,reducer_live.go,emergency_flatten.go}` (`hedge_group.ref` 그룹 바인딩·단독 `live` 거부, 전 멤버 `realm.sock` 바인딩, 멀티-`Realm` 리듀서·`group.wal.jsonl` 통합, 오프라인 `--hedge-group-config` 정본 청산 연결), `cmd/parangsae/{live.go,live_test.go}` (`--hedge-group-config` 단일 멀티-`Realm` 프로세스 호스팅 연결)
- **Type / Scope**: Tier 3 Generic Multi-Realm Process & Cross-Realm Risk Coordinator (Outside `courtSourceDirs`)
- **Proposed Changes**:
  - `RunLiveHedgeGroup`·`DissolveHedgeGroup`: §6.3 단일 멀티-`Realm` 프로세스(`hedge_group.ref`, `group.wal.jsonl`, 락 순서, 전 멤버 `realm.sock`, 단일 배치 `PRE_SUBMIT`, 단일 `snapshot.json` 컴팩션).
  - Cross-Realm Risk Coordinator: §6.3 직교 2축(`entry_halted` ⊥ `CoordIdle..CoordEscalated`), `CoordinatorSnapshot`(`DeleverageRelaxStep`)/`UnderlyingImbalanceState`, `rollover_rule`·`group_daily_baseline`(멤버 `"external_cashflow"` 반영), `CoordGuardedWait` REST 선행 확인, 다운타임 `"liquidation_or_adl"` 재평가, `knownBaseFeeDust`, `ReplayMultiRealmForensic`, `--dissolve`.

#### Phase 3a: Hyperliquid·토큰화 주식 리서치 규칙 & `Court` `v2` 검증

*Phase 2a 안정화 후 착수하며 `courtSourceDirs` 무변경으로 Phase 1–2 영수증 유효성을 유지합니다.*

##### Item 11. 형제 Tier 0 확장 규칙(`internal/tokenizedspec`, `internal/hlmargin`), Phase 3a CSV 수집기 및 `Court` `v2` 검증 기반

- **Create**: `internal/tokenizedspec/{rules.go,code_version.go,code_version_test.go,rules_test.go}`, `internal/hlmargin/{margin.go,code_version.go,code_version_test.go,margin_test.go}`, `internal/ingest/csv/{mark_index.go,funding.go}`
- **Modify**: `spec/arch/policy.json`, `spec/markets/{venues.json,instruments.json,listings.json}`, `cmd/parangsae/import.go`
- **Type / Scope**: Tier 0 Sibling Extension Rules & Phase 3a CSV Ingest
- **Proposed Changes**:
  - `spec/arch/policy.json`(`internal/{tokenizedspec,hlmargin}`, `no_clock_wall_modules`, `cmd` 의존)·`spec/markets/*.json`(Hyperliquid·토큰화 주식) 갱신.
  - 형제 Tier 0 `internal/tokenizedspec`(§3.2 `NewProvider`·`CheckEntry`·`QuoteAsset == AccountBaseCurrency`·`UnderlyingRefClose <= 0`·`MaxPositionAbsQty`[`max(0, AccountEquity)`·`UnderlyingClosed`·`OtherPositionsGrossNotional`·`LotStep`]·`ValidateRunConfig`, `code_version_test.go`, `CombineAssetSpecProviders`)·`internal/hlmargin`(§3.2 `MarginRules()["HYPERLIQUID"]`, `MarginCross` `MM = IM/2`, HIP-3 `MarginIsolated` `im_deduction`, `code_version_test.go`), `internal/ingest/csv/{mark_index,funding}.go`, `cmd/parangsae/import.go`(`mark-index-csv`·`funding-csv`).
  - Phase 3a 전략(`cmd/parangsae/strategy_<name>.go`)·`strategy_registry.go`/`strategy_code_versions.go` 등록은 Item 11 후 첫 Phase 3a 리서치 PR에서 사전등록과 함께 추가([D9](#resolved-design-decisions), [D10](#resolved-design-decisions)).

#### Phase 3b: Hyperliquid L1 CLOB 실거래 어댑터

*Phase 2b 완료와 Phase 3a 해당 자산군 `PROVEN_VALID` 확보 둘 다 충족한 뒤 착수합니다.*

##### Item 12. `internal/execution` `OnChainCLOBProtocol` 및 `internal/venue/hyperliquid` 어댑터

- **Create**: `internal/execution/{onchain_clob.go,onchain_clob_test.go}`, `internal/venue/hyperliquid/{client.go,msgpack.go,signer_eip712.go,ws_feed.go,meta_reconcile.go,rate_budget.go,hyperliquid_test.go}`
- **Modify**: `go.mod`, `go.sum`, `spec/arch/policy.json`, `internal/execution/{reducer_live.go,wal.go,wal_replay.go,reconcile.go,emergency_flatten.go}`, `internal/secrets/{sets.go,redact.go,secrets_test.go}`, `cmd/parangsae/{live.go,live_ports.go,emergency_flatten.go}`
- **Type / Scope**: Tier 3 On-Chain CLOB Protocol + Tier 4 (`market_net`, `exec_net`, `tx_sign`) Hyperliquid L1 Adapter
- **Proposed Changes**:
  - `spec/arch/policy.json`(`internal/venue/hyperliquid` [`market_net`, `exec_net`, `tx_sign`], `github.com/decred/dcrd/dcrec/secp256k1/v4 v4.4.0`·`golang.org/x/crypto v0.35.0`, `allowed_ext_importers["internal/venue/hyperliquid"]` [`github.com/coder/websocket`·`secp256k1/v4`·`x/crypto`]), `internal/secrets`(`HYPERLIQUID_{PAPER|LIVE}[_<ACC>]_*`), `cmd/parangsae/{live,live_ports,emergency_flatten}.go`(`hlmargin.NewProvider()` 연결).
  - `OnChainCLOBProtocol`(`onchain_clob.go`): `ApplyTransition`(228-셀), §6.2 `[estimatedServerMs - 48h, +24h]` 논스 가드(`HaltClockDrift`), 필수 `expiresAfter = estimatedServerMs + 5000`·비상청산 드레인, `scheduleCancel` `>= 5000ms`·일일 10회, 단일 논스 직렬화기·Step 1 `lastNonce` 복원, 128-bit `cloid` `"0x"` 정규화.
  - `internal/venue/hyperliquid`: 순수 Go `secp256k1/v4`·`x/crypto` + `msgpack.go`(최대 5유효숫자·`6 - szDecimals` 소수 제한 방향별 양자화 후 말미 `0` 제거; 키 순서 `order`→`type,orders,grouping` [`grouping: "na"`] / `a,b,p,s,r,t[,c]` [`t: {"limit": {"tif": "Gtc"|"Ioc"|"Alo"}}`; `OrderStopLimit`은 `v2`에서 `ErrOrderRejected` 거부]; `cancelByCloid`→`type,cancels` / `asset,cloid`; `scheduleCancel`→`type,time`). trade-only agent key + Phantom Agent EIP-712(`name="Exchange"`, `version="1"`, `chainId=1337`, `verifyingContract=0x00...00`, `source="a"|"b"`) `keccak256(msgpack(action) || nonce_be64 || vault [0x00|0x01||20B] || expires [생략|0x00||be64])` + 고정 벡터(`hyperliquid_test.go`). `/info`(`venuehttp.PostReadRPC`)·HIP-3 `dex`·`MarginIsolated`(`marginUsed`)·`Cash["USDC"] = crossMarginSummary.accountValue - Σ_cross unrealizedPnl`·`szDecimals` 5-유효숫자 `TickTable` 대사, `QueryOrder` `unknownOid`→`userFillsByTime`, `PrepareAndSignScheduleCancel`, WS(`l2Book`, `userFills`, `activeAssetCtx`), `rate_budget.go`(취소 우선).

#### Cross-Phase: 문서, 스크립트, CI 갱신 (PR별 함께 반영)

*각 Phase/PR에서 심볼·게이트 변경과 함께 원자 반영합니다. 아래 Item 13에 태그된 각 파일은 해당 PR의 Items 1–12 변경 목록(write allowlist)에 포함됩니다.*

##### Item 13. CI 게이트, 검증 스크립트 및 문서 동기화 (PR 귀속 명시)

- **Create**: 신설 패키지별 `README.md` (`internal/{spec,venue/venuehttp}/README.md` [PR 1a], `internal/{event/codec,signal,runtime,storage/parquet,report,venue/kis,ingest/binancevision,ingest/yahoo,ingest/csv}/README.md` [PR 1b], `internal/{execution,venue/binance}/README.md` [Phase 2a], `internal/{tokenizedspec,hlmargin}/README.md` [Phase 3a], `internal/venue/hyperliquid/README.md` [Phase 3b])
- **Modify**: `.gitignore` (**PR 1b** — `/.parangsae_data/` 추가 및 삭제된 `data/*.go`용 구 예외 `!/data/*.go` 제거), `scripts/verify.sh` (**PR 1b**), `scripts/build_release.sh` (**PR 1b** — `spec/markets/*.json` 릴리스 타르볼 번들링), `internal/archcheck/release_build_test.go` (**PR 1b** — 임시 레포 픽스처에 `spec/markets/*.json` 추가 및 아카이브 포함 검증), `scripts/README.md` (**PR 1b**), `.github/workflows/ci.yml` (**Phase 0/PR 1b/Phase 2a**), `.github/workflows/verify-heavy.yml` (**PR 1b**), `.env.example` (**Phase 2a/3b** — §6.1 멀티-`Realm` 키 템플릿 반영), `AGENTS.md`·`README.md`·`CONTRIBUTING.md`·`research/README.md`(**PR 1b** — `internal/pit`·`/data/` 서술 동기화)·`benchmarks/compare.md`·`docs/{architecture.md,court.md,brokers.md,quickstart.md}`·기존 변경 패키지 `README.md`(`internal/secrets/README.md` [PR 1a/Phase 2a/Phase 3b], `internal/archcheck/README.md` [Phase 0/PR 1b], `internal/{fixed,timeline,ledger,forward,eval,court,event,event/rights,event/tender,ingest,ingest/fchart,ingest/opendart}/README.md` [PR 1b], `cmd/parangsae/README.md` [Phase 0/PR 1b/Phase 2a/Phase 2b] — **심볼을 변경·삭제하는 해당 PR에 함께 반영**)
- **Type / Scope**: CI Gates & Documentation Anchor Sync
- **Proposed Changes**:
  - `scripts/{verify.sh,build_release.sh}` (**PR 1b**): `cmd_go`에서 `go test -race` CGO 보존을 위해 `CGO_ENABLED=0`을 빌드 호출에만 인라인(`CGO_ENABLED=0 go build ./...`, `CGO_ENABLED=0 go build -o "$tmp_dir/" ./cmd/...`; `build_current_binary`·`build_base_binary` 동일). `build_release.sh`에 `spec/markets/*.json` 번들링 + `release_build_test.go` 검증 추가. `REALDATA_DEFAULT_DIR=.parangsae_data/realdata_20261224`, `check_file_size` `.parangsae_data/*`(`scripts/README.md`), `trial-log` 순수 bash+단일 `go.mod`, `realdata`(`R08`·`R09`·`R12`·`R13`)·`receipts`(`R10`)·`bench`(15회 `cmp -s`, 비서명 `--scratch-trial-log` `signature_base64`/`key_id`/`issued_at` 생략) Parquet 전환, `RECEIPT_IDENTITY_FIELDS` `v2` 키(`court_code_version`, `strategy_code_sha256`, `asset_spec_code_sha256`, `key_id`, `issued_at`, `signature_base64`, `record_sha256`) 갱신.
  - CI·문서: `ci.yml` `govulncheck@v1.1.4 ./...`(P0)·`ubuntu-latest`/`macos-latest` `go test -count=1 ./internal/signal`(PR 1b)·크로스-OS `archcheck`(P2a), `verify-heavy.yml`(PR 1b) 주간 cron·`timeout-minutes` 상향, PR별 `file.go:Symbol` 앵커·`README.md` 동기화.

### Verification Plan

- **Build & Static Analysis**: 매 PR(PR 1b는 최종 커밋, 중간 커밋은 변경 패키지 `go test`)에서 `CGO_ENABLED=0 go build ./...`, `CGO_ENABLED=0 go build ./cmd/parangsae`, `./scripts/verify.sh go`, `scripts/check_go_comments.py`, `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...`, `go test -count=1 -race ./internal/archcheck`(§1.2·§7.2 전 규칙 + `agent_guardrails_test.go` + `markdown_refs` + `release_build_test.go`) 통과.
- **Unit, Property & Fuzz Tests**:
  - **§2–§3**: `Int128` 산술·`RoundingDust <= 1 ULP`, `unsafe.Sizeof(timeline.Fact{}) <= 144`, 25종 `FactKind`, `partitions[].path`·`.spill-*` 외부 병합정렬·월별 지연 오픈·`fdCacheCap`·SHA-256 캐시, NYSE US DST 산술·`Calendar.Is24x7()`, `szDecimals` 5-유효숫자 `TickTable`, `FuzzInt128MulDivMatchesBigRat`·`FuzzInt128StringAndBinaryRoundTrip`.
  - **§4**: `NewGLControl`·`OpenLots` 불변식(`102`–`106` 멀티슬리브 로트 변이 포함)·`.RT` 슬리브별 `EntitlementSpecs`, `FXLookup` 3단계, `MarkQuote`(`IndexPrice`/`UnderlyingRefClose`), `ApplyCorpAction` 12종, KRX 공매도(`Cover` 수수료 상계·`MaturityAvailUs`·`BorrowPayable`), `ApplyFX`, `CrossEquity`/`AccountEquity`/`FreeMargin`, `margin_cex_perp.go`·`MarginIsolated` `LockedCollateral == 0`, `FuzzDoubleEntryConservation`·`FuzzTwoTierDoubleEntryConservation`.
  - **§5·§7**: `internal/signal` 9종(`NewRegime4Axis`·`Snapshot`/`Restore`), `internal/event`·`codec`(`QuarantinedDisclosure.UnreadFields []string`), `runtime.Run` 5단계·`EquityCurve` 버킷 샘플링, `ApplyTransition`(170/228-셀), `VenueMechanics`(`TIFDay` 장중/종가), `OpenForensic` 0-ULP.
  - **§8**: `trials.jsonl` 9→10행(`trial_log_v2_test.go`), `ReturnsFromCurve`·`FormatStatFloat`·`ComputeHACDSR`(독립 수학 오라클 대조), P1(`DisclosureDetail` 타입 변이)–P4(`RealizedNetPnL_u`·`1×` 세율), 3계층 코드 버전, Ed25519·`ReceiptVerifier`·온라인 스펙 호환성(`SelectsByFilings` 기동/장중 지연 대사 포함), `venuehttp.PostReadRPC`.
  - **§6**: `RunLiveSingleRealm`/`RunLiveMultiSleeve`/`RunLiveHedgeGroup`/`DissolveHedgeGroup`, `--bootstrap-from-broker`(KIS T+2·미체결 0·`InitialMargin`), KIS 체결 `Fee`/`Tax` 원 단위 누적 델타, Step 1–3·14일 프루닝·`C0`→`C1`→`C2` 컴팩션, `OnChainCLOBProtocol`(Hyperliquid `Cash["USDC"]`·논스·`expiresAfter`·EIP-712 벡터), Coordinator(`CoordDeleveraging` vs `ImbalancesByUnderlying` 우선순위·선행 취소 배리어), `RunEmergencyFlatten`, `./scripts/verify.sh heavy-fuzz`(`FUZZTIME=60s`).
- **Performance & Memory Budget Gate**: 1.58억 팩트 Parquet 단일·`maxParallelRuns` 스윕 `HeapInuse <= 2 GiB`(OS RSS 병행), 8코어 NVMe `Court` 36회 `<= 15m`, 스칼라 핫패스 `testing.AllocsPerRun == 0`; Phase 2a `10,000`건 WAL 리플레이 `<= 1s`, 컴팩션 `<= 200ms`.
- **E2E / Integration**:
  - **Phase 1**: `legacy (v1)` KRX 베이스라인 대비 체결가·체결수량·수수료·거래세·무이자(`rf=0`) `FinalEquity` 상대오차 `<= 1e-6`(일복리 `RFEnd`·Lo(2002) HAC `DSR`은 별도 수학 참조 오라클 대조), `realdata`(`R08`·`R09`·`R12`·`R13`)·`receipts`(`R10`)·`bench`(15회 `cmp -s`), Binance Spot/Perp·`Court` `v2`·`export-jsonl` E2E.
  - **Phase 2a**: CI(모의 거래소 + 선택 Binance Testnet: `paper`→`ReconcileLiveSpecs`→WAL→`OpenForensic` 0-ULP, 컴팩션·크래시 복구, 혼용/위조 거부, MTM 킬스위치, `emergency-flatten`, KIS `--sleeves-config`·`ReplayMultiSleeveForensic`) + 수동 사인오프(KIS 모의·Binance Testnet 24h `paper`).
  - **Phase 2b / 3a / 3b**: `--hedge-group-config` Binance Testnet 캐리·장애 주입·`hedge_group.ref` 차단(Phase 2b) → Phase 3a `PROVEN_VALID` 확보 후 Hyperliquid Testnet EIP-712·HIP-3 `MarginIsolated`·주말 `PreCloseRampSteps[]`·이종 거래소 헤지 검증(Phase 3b).
