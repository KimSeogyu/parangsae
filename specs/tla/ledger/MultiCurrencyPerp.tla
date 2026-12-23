------------------------- MODULE MultiCurrencyPerp -------------------------
\* Multi-currency cash, FX conversion, margin locking, funding, and
\* mark-price liquidation model for parangsae internal/ledger.

EXTENDS Integers, FiniteSets

CONSTANTS
  Currencies,
  MaxCash,
  MaxPrice,
  MaxQty,
  MaxPriceStep,
  InitMarginPct,
  MaintMarginPct,
  MaxSteps

ASSUME
  /\ Currencies = {"USD", "USDT"}
  /\ MaxCash > 0
  /\ MaxPrice > 0
  /\ MaxQty > 0
  /\ MaxPriceStep > 0
  /\ InitMarginPct >= MaintMarginPct
  /\ MaintMarginPct > 0
  /\ MaxSteps > 0

VARIABLES
  cash,
  initial,
  fxFlow,
  posQty,
  entryPrice,
  markPrice,
  lockedMargin,
  realizedPnL,
  fundingNet,
  insuranceAbsorb,
  step,
  lastLiquidated,
  prevBelowMaint,
  prevAbsQty,
  exposedWhileBelowMaint

vars == <<
  cash, initial, fxFlow, posQty, entryPrice, markPrice, lockedMargin,
  realizedPnL, fundingNet, insuranceAbsorb, step,
  lastLiquidated, prevBelowMaint, prevAbsQty, exposedWhileBelowMaint
>>

Abs(x) == IF x < 0 THEN -x ELSE x
Sign(x) == IF x > 0 THEN 1 ELSE IF x < 0 THEN -1 ELSE 0
CeilDiv(a, b) == (a + b - 1) \div b

UnrealizedPnL == posQty * (markPrice - entryPrice)
AccountEquity == cash["USD"] + cash["USDT"] + lockedMargin + UnrealizedPnL
MaintReq100 == Abs(posQty) * markPrice * MaintMarginPct
IsBelowMaint == (posQty # 0) /\ (100 * AccountEquity < MaintReq100)

Init ==
  /\ cash = [c \in Currencies |-> 2]
  /\ initial = [c \in Currencies |-> 2]
  /\ fxFlow = [c \in Currencies |-> 0]
  /\ posQty = 0
  /\ entryPrice = 0
  /\ markPrice = 2
  /\ lockedMargin = 0
  /\ realizedPnL = 0
  /\ fundingNet = 0
  /\ insuranceAbsorb = 0
  /\ step = 0
  /\ lastLiquidated = FALSE
  /\ prevBelowMaint = FALSE
  /\ prevAbsQty = 0
  /\ exposedWhileBelowMaint = FALSE

RecordStep(isLiq, exposed) ==
  /\ step' = step + 1
  /\ lastLiquidated' = isLiq
  /\ prevBelowMaint' = IsBelowMaint
  /\ prevAbsQty' = Abs(posQty)
  /\ exposedWhileBelowMaint' = (exposedWhileBelowMaint \/ exposed)

ConvertFX(from, to, amt) ==
  /\ step < MaxSteps
  /\ ~IsBelowMaint
  /\ from \in Currencies
  /\ to \in Currencies
  /\ from # to
  /\ amt \in 1..cash[from]
  /\ cash[to] + amt <= MaxCash
  /\ cash' = [cash EXCEPT ![from] = cash[from] - amt, ![to] = cash[to] + amt]
  /\ fxFlow' = [fxFlow EXCEPT ![from] = fxFlow[from] - amt, ![to] = fxFlow[to] + amt]
  /\ UNCHANGED <<initial, posQty, entryPrice, markPrice, lockedMargin, realizedPnL, fundingNet, insuranceAbsorb>>
  /\ RecordStep(FALSE, FALSE)

OpenOrIncrease(side, qty) ==
  /\ step < MaxSteps
  /\ ~IsBelowMaint
  /\ side \in {-1, 1}
  /\ qty \in 1..MaxQty
  /\ posQty = 0 \/ Sign(posQty) = side
  /\ LET newQ == posQty + side * qty
         newEntry == IF posQty = 0 THEN markPrice
                     ELSE (Abs(posQty) * entryPrice + qty * markPrice) \div Abs(newQ)
         addMargin == CeilDiv(qty * markPrice * InitMarginPct, 100)
         newEq == cash["USD"] + cash["USDT"] + lockedMargin + newQ * (markPrice - newEntry)
     IN /\ Abs(newQ) <= MaxQty
        /\ cash["USDT"] >= addMargin
        /\ lockedMargin + addMargin <= MaxCash
        /\ 100 * newEq >= Abs(newQ) * markPrice * MaintMarginPct
        /\ cash' = [cash EXCEPT !["USDT"] = cash["USDT"] - addMargin]
        /\ lockedMargin' = lockedMargin + addMargin
        /\ posQty' = newQ
        /\ entryPrice' = newEntry
        /\ UNCHANGED <<initial, fxFlow, markPrice, realizedPnL, fundingNet, insuranceAbsorb>>
        /\ RecordStep(FALSE, IsBelowMaint)

ReduceOrClose(qty) ==
  /\ step < MaxSteps
  /\ ~IsBelowMaint
  /\ posQty # 0
  /\ qty \in 1..Abs(posQty)
  /\ LET pnl == IF posQty > 0 THEN qty * (markPrice - entryPrice)
                ELSE qty * (entryPrice - markPrice)
         relMargin == (lockedMargin * qty) \div Abs(posQty)
         newCash == cash["USDT"] + relMargin + pnl
         newQ == IF posQty > 0 THEN posQty - qty ELSE posQty + qty
         newEntry == IF newQ = 0 THEN 0 ELSE entryPrice
     IN /\ newCash >= 0
        /\ newCash <= MaxCash
        /\ cash' = [cash EXCEPT !["USDT"] = newCash]
        /\ lockedMargin' = lockedMargin - relMargin
        /\ posQty' = newQ
        /\ entryPrice' = newEntry
        /\ realizedPnL' = realizedPnL + pnl
        /\ UNCHANGED <<initial, fxFlow, markPrice, fundingNet, insuranceAbsorb>>
        /\ RecordStep(FALSE, FALSE)

ApplyFunding(rate) ==
  /\ step < MaxSteps
  /\ ~IsBelowMaint
  /\ posQty # 0
  /\ rate \in {-1, 1}
  /\ LET f == -Sign(posQty) * rate
     IN \/ /\ f = 1
           /\ cash["USDT"] + 1 <= MaxCash
           /\ cash' = [cash EXCEPT !["USDT"] = cash["USDT"] + 1]
           /\ lockedMargin' = lockedMargin
           /\ fundingNet' = fundingNet + 1
        \/ /\ f = -1
           /\ IF cash["USDT"] >= 1 THEN
                /\ cash' = [cash EXCEPT !["USDT"] = cash["USDT"] - 1]
                /\ lockedMargin' = lockedMargin
                /\ fundingNet' = fundingNet - 1
              ELSE
                /\ lockedMargin >= 1
                /\ cash' = cash
                /\ lockedMargin' = lockedMargin - 1
                /\ fundingNet' = fundingNet - 1
  /\ UNCHANGED <<initial, fxFlow, posQty, entryPrice, markPrice, realizedPnL, insuranceAbsorb>>
  /\ RecordStep(FALSE, FALSE)

MarkPriceMove(newP) ==
  /\ step < MaxSteps
  /\ ~IsBelowMaint
  /\ newP \in 1..MaxPrice
  /\ newP # markPrice
  /\ Abs(newP - markPrice) <= MaxPriceStep
  /\ markPrice' = newP
  /\ UNCHANGED <<cash, initial, fxFlow, posQty, entryPrice, lockedMargin, realizedPnL, fundingNet, insuranceAbsorb>>
  /\ RecordStep(FALSE, FALSE)

Liquidate ==
  /\ step < MaxSteps
  /\ posQty # 0
  /\ IsBelowMaint
  /\ LET pnl == posQty * (markPrice - entryPrice)
         rawCash == cash["USDT"] + lockedMargin + pnl
     IN /\ IF rawCash >= 0 THEN
             /\ rawCash <= MaxCash
             /\ cash' = [cash EXCEPT !["USDT"] = rawCash]
             /\ insuranceAbsorb' = insuranceAbsorb
           ELSE
             /\ cash' = [cash EXCEPT !["USDT"] = 0]
             /\ insuranceAbsorb' = insuranceAbsorb + (-rawCash)
        /\ realizedPnL' = realizedPnL + pnl
        /\ lockedMargin' = 0
        /\ posQty' = 0
        /\ entryPrice' = 0
        /\ UNCHANGED <<initial, fxFlow, markPrice, fundingNet>>
        /\ RecordStep(TRUE, FALSE)

Done ==
  /\ step = MaxSteps
  /\ UNCHANGED vars

Next ==
  \/ \E from, to \in Currencies, amt \in 1..MaxCash : ConvertFX(from, to, amt)
  \/ \E side \in {-1, 1}, qty \in 1..MaxQty : OpenOrIncrease(side, qty)
  \/ \E qty \in 1..MaxQty : ReduceOrClose(qty)
  \/ \E rate \in {-1, 1} : ApplyFunding(rate)
  \/ \E newP \in 1..MaxPrice : MarkPriceMove(newP)
  \/ Liquidate
  \/ Done

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ cash \in [Currencies -> 0..MaxCash]
  /\ initial \in [Currencies -> 0..MaxCash]
  /\ fxFlow \in [Currencies -> -MaxCash..MaxCash]
  /\ posQty \in -MaxQty..MaxQty
  /\ entryPrice \in 0..MaxPrice
  /\ (posQty = 0) <=> (entryPrice = 0)
  /\ markPrice \in 1..MaxPrice
  /\ lockedMargin \in 0..MaxCash
  /\ (posQty = 0) => (lockedMargin = 0)
  /\ realizedPnL \in -(MaxPrice * MaxQty * MaxSteps)..(MaxPrice * MaxQty * MaxSteps)
  /\ fundingNet \in -MaxSteps..MaxSteps
  /\ insuranceAbsorb \in 0..(MaxPrice * MaxQty * MaxSteps)
  /\ step \in 0..MaxSteps
  /\ lastLiquidated \in BOOLEAN
  /\ prevBelowMaint \in BOOLEAN
  /\ prevAbsQty \in 0..MaxQty
  /\ exposedWhileBelowMaint \in BOOLEAN

ConservationHolds ==
  /\ cash["USD"] = initial["USD"] + fxFlow["USD"]
  /\ cash["USDT"] + lockedMargin =
       initial["USDT"] + fxFlow["USDT"] + realizedPnL + fundingNet + insuranceAbsorb
  /\ cash["USD"] + cash["USDT"] + lockedMargin + UnrealizedPnL =
       initial["USD"] + initial["USDT"] + realizedPnL + UnrealizedPnL + fundingNet + insuranceAbsorb

LiquidationTriggersBelowMaintenance ==
  /\ (IsBelowMaint => posQty # 0)
  /\ (lastLiquidated => prevBelowMaint)

NoNewExposureBelowMaintenance ==
  /\ (~exposedWhileBelowMaint)
  /\ (prevBelowMaint => Abs(posQty) <= prevAbsQty)

=============================================================================
