package execution

import (
	"context"
	"time"
)

type streamLoopOpts struct {
	feedCh <-chan FeedEvent
	errCh  *<-chan error
	tick   <-chan time.Time
	onErr  func(error)
	onEv   func(FeedEvent) error
	onTick func() error
}

func streamFeedLoop(ctx context.Context, o streamLoopOpts) error {
	for {
		done, err := stepStreamOnce(ctx, &o)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func stepStreamOnce(ctx context.Context, o *streamLoopOpts) (bool, error) {
	var ec <-chan error
	if o.errCh != nil {
		ec = *o.errCh
	}
	select {
	case <-ctx.Done():
		return true, nil
	case err, ok := <-ec:
		if !ok {
			o.errCh = nil
		} else if err != nil {
			o.onErr(err)
		}
		return false, nil
	case ev, ok := <-o.feedCh:
		if !ok {
			return true, o.onTick()
		}
		return false, o.onEv(ev)
	case <-o.tick:
		return false, o.onTick()
	}
}

func drainStreamChannel(ctx context.Context, feedCh <-chan FeedEvent, errCh <-chan error, onEv func(FeedEvent) error) error {
	for feedCh != nil {
		done, err := stepDrainOnce(ctx, &feedCh, &errCh, onEv)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
	return nil
}

func stepDrainOnce(ctx context.Context, feedCh *<-chan FeedEvent, errCh *<-chan error, onEv func(FeedEvent) error) (bool, error) {
	select {
	case <-ctx.Done():
		return true, nil
	case err, ok := <-*errCh:
		if !ok {
			*errCh = nil
			return false, nil
		}
		return err != nil, err
	case ev, ok := <-*feedCh:
		if !ok {
			*feedCh = nil
			return true, nil
		}
		return false, onEv(ev)
	}
}
