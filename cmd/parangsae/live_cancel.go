package main

import (
	"context"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (r *liveRunner) syncWorkingOrders(ctx context.Context, todayDate timeline.Date) error {
	_, syncErr := r.guard.SyncWorkingOrders(ctx, todayDate)
	if err := r.bookMissingFills(todayDate); err != nil {
		return err
	}
	return syncErr
}

func (r *liveRunner) cancelWorkingOrder(ctx context.Context, todayDate timeline.Date, clientOrderID string) error {
	_, cancelErr := r.guard.CancelOrder(ctx, clientOrderID)
	if errors.Is(cancelErr, execution.ErrCancelDenied) {
		if syncErr := r.syncWorkingOrders(ctx, todayDate); syncErr != nil {
			return syncErr
		}
		if afterSync, hasSync := r.guard.Order(clientOrderID); hasSync && afterSync.State.IsTerminal() {
			return nil
		}
		return cancelErr
	}
	if err := r.bookMissingFills(todayDate); err != nil {
		return err
	}
	return cancelErr
}
