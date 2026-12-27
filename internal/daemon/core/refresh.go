package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/ipc"
)

type refreshCall struct {
	id      string
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	waiters int
	err     error
}

func (c *Core) RefreshSubscriptions(ctx context.Context, ids ...string) error {
	ctx, cancel := c.operationContext(ctx)
	defer cancel()
	missing := make(map[string]bool, len(ids))
	for _, id := range ids {
		missing[id] = true
	}
	var calls []*refreshCall
	c.stMu.Lock()
	if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
		c.stMu.Unlock()
		return err
	}
	// replacing an expired call in place must not publish a new snapshot
	refreshesBefore := len(c.refreshes)
	for _, sub := range c.state.Subscriptions {
		if sub.URL == "" || len(ids) != 0 && !missing[sub.ID] {
			continue
		}
		delete(missing, sub.ID)
		call := c.refreshes[sub.ID]
		if call == nil || call.ctx.Err() != nil {
			job, stop := context.WithTimeout(c.ctx, ipc.Timeout)
			call = &refreshCall{id: sub.ID, ctx: job, cancel: stop, done: make(chan struct{})}
			c.refreshes[sub.ID] = call
			c.work.Go(func() { c.runRefresh(call, sub) })
		}
		call.waiters++
		calls = append(calls, call)
	}
	if len(c.refreshes) != refreshesBefore {
		c.publishLocked()
	}
	c.stMu.Unlock()

	var failures []error
	for _, id := range ids {
		if missing[id] {
			failures = append(failures, fmt.Errorf("subscription not found: %s", id))
		}
	}
	for i, call := range calls {
		select {
		case <-call.done:
			if call.err != nil {
				failures = append(failures, fmt.Errorf("subscription %s: %w", call.id, call.err))
			}
		case <-ctx.Done():
			c.stMu.Lock()
			for _, remaining := range calls[i:] {
				remaining.waiters--
				if remaining.waiters == 0 {
					remaining.cancel()
				}
			}
			c.stMu.Unlock()
			return errors.Join(append(failures, ctx.Err())...)
		}
	}
	return errors.Join(failures...)
}

func (c *Core) runRefresh(call *refreshCall, sub store.Subscription) {
	next, err := c.subs.Refresh(call.ctx, sub)
	c.stMu.Lock()
	if err == nil {
		err = c.waitWriterLocked(call.ctx)
	}
	if err == nil {
		err = c.writeLocked(call.ctx, func(ctx context.Context) error {
			state := c.editableState()
			i, err := subIndex(state.Subscriptions, next.ID)
			if err != nil {
				return err
			}
			stale := assign(state.Subscriptions[i].Nodes, next.Nodes, next.ID)
			next.Collapsed = state.Subscriptions[i].Collapsed
			state.Subscriptions[i] = next
			return c.updateSubscription(ctx, state, next.ID, next.Nodes, stale...)
		})
	}
	if err != nil {
		err = cmp.Or(call.ctx.Err(), err)
	}
	call.cancel()
	call.err = err
	if c.refreshes[call.id] == call {
		delete(c.refreshes, call.id)
	}
	c.publishLocked()
	close(call.done)
	c.stMu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("cannot refresh subscription ", call.id, ": ", err)
	}
}
