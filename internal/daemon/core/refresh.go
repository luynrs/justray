package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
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
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(8, len(selected)) {
		wg.Go(func() {
			for i := range jobs {
				errs[i] = c.refresh(ctx, selected[i])
			}
		})
	}
dispatch:
	for i := range selected {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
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

func (c *Core) sanitizeRefs(state *store.State, updated store.Subscription) bool {
	missing := func(ref domain.NodeRef) bool {
		return ref.SubscriptionID == updated.ID && !slices.ContainsFunc(updated.Nodes, func(n domain.Node) bool { return n.ID == ref.NodeID })
	}
	status := c.conn.Status()
	for _, ref := range []*domain.NodeRef{&state.Active, &state.Last} {
		if ref.NodeID != "" && missing(*ref) {
			*ref = domain.NodeRef{}
		}
	}
	if state.Pending != nil && missing(state.Pending.Ref) {
		state.Pending = nil
	}
	return status.Connected && missing(status.NodeRef)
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
		if err := c.drainProbes(ctx); err != nil {
			return err
		}
		state := c.current()
		i, err := subIndex(state.Subscriptions, next.ID)
		if err != nil {
			return err
		}
		prev := state.Subscriptions[i]
		changed := assign(prev.Nodes, next.Nodes)
		state.Subscriptions[i] = next
		dropConn := c.sanitizeRefs(&state, next)
		if err := c.commit(state); err != nil {
			return err
		}
		c.stMu.Lock()
		for _, id := range changed {
			delete(c.probes, domain.NodeRef{SubscriptionID: next.ID, NodeID: id})
		}
		c.stMu.Unlock()
		ctx = context.WithoutCancel(ctx)
		if dropConn {
			return c.external(func() error { return c.conn.Disconnect(ctx) })
		}
		if status := c.conn.Status(); status.Connected && status.NodeRef.SubscriptionID == next.ID {
			node, ref, err := find(state.Subscriptions, status.NodeRef)
			if err != nil {
				return err
			}
			return c.external(func() error { return c.conn.Apply(ctx, node, ref, state.Settings, status.Tun) })
		}
		return nil
	})
	if err == nil {
		<-change.done
		err = change.err
	}
}
