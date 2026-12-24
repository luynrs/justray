package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/ipc"
)

type refreshCall struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	waiters int
	err     error
}

func (c *Core) RefreshSubscriptions(ctx context.Context, ids ...string) error {
	ctx, cancel := c.context(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	missing := make(map[string]bool, len(ids))
	for _, id := range ids {
		missing[id] = true
	}
	var selected []string
	c.stMu.Lock()
	for _, sub := range c.state.Subscriptions {
		if sub.URL != "" && (len(ids) == 0 || missing[sub.ID]) {
			selected = append(selected, sub.ID)
			delete(missing, sub.ID)
		}
	}
	c.stMu.Unlock()

	var failures []error
	for _, id := range ids {
		if missing[id] {
			failures = append(failures, fmt.Errorf("subscription not found: %s", id))
		}
	}
	errs := make([]error, len(selected))
	jobs := make(chan int, len(selected))
	for i := range selected {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(8, len(selected)) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				errs[i] = c.refresh(ctx, selected[i])
			}
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			failures = append(failures, fmt.Errorf("subscription %s: %w", selected[i], err))
		}
	}
	refreshErr := errors.Join(failures...)
	if err := ctx.Err(); err != nil && !errors.Is(refreshErr, err) {
		return errors.Join(refreshErr, err)
	}
	return refreshErr
}

func (c *Core) refresh(ctx context.Context, id string) error {
	var call *refreshCall
	for {
		c.stMu.Lock()
		if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
			c.stMu.Unlock()
			return err
		}
		call = c.refreshes[id]
		if call != nil && call.ctx.Err() != nil {
			c.stMu.Unlock()
			select {
			case <-call.done:
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		if call == nil {
			i, err := subIndex(c.state.Subscriptions, id)
			if err != nil {
				c.stMu.Unlock()
				return err
			}
			jobCtx, cancelJob := context.WithTimeout(c.ctx, ipc.Timeout)
			call = &refreshCall{ctx: jobCtx, cancel: cancelJob, done: make(chan struct{})}
			c.refreshes[id] = call
			c.publishLocked()
			go c.runRefresh(call, c.state.Subscriptions[i])
		}
		call.waiters++
		c.stMu.Unlock()
		break
	}
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		c.stMu.Lock()
		call.waiters--
		if call.waiters == 0 {
			call.cancel()
		}
		c.stMu.Unlock()
		return ctx.Err()
	}
}

func (c *Core) runRefresh(call *refreshCall, sub store.Subscription) {
	var err error
	defer func() {
		if err != nil && call.ctx.Err() != nil {
			err = call.ctx.Err()
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Error("cannot refresh subscription ", sub.ID, ": ", err)
		}
		call.cancel()
		c.stMu.Lock()
		call.err = err
		delete(c.refreshes, sub.ID)
		c.publishLocked()
		close(call.done)
		c.stMu.Unlock()
	}()
	next, err := c.subs.Refresh(call.ctx, sub)
	if err != nil {
		return
	}
	change, err := c.begin(call.ctx, true, func(ctx context.Context) error {
		state := c.current()
		i, err := subIndex(state.Subscriptions, next.ID)
		if err != nil {
			return err
		}
		stale := assign(state.Subscriptions[i].Nodes, next.Nodes, next.ID)
		state.Subscriptions[i] = next
		return c.updateSubscription(ctx, state, next, stale...)
	})
	if err == nil {
		<-change.done
		err = change.err
	}
}
