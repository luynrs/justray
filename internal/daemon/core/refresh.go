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
			failures = append(failures, fmt.Errorf("%s: %w", selected[i], err))
		}
	}
	refreshErr := errors.Join(failures...)
	if err := ctx.Err(); err != nil && !errors.Is(refreshErr, err) {
		return errors.Join(refreshErr, err)
	}
	return refreshErr
}

func (c *Core) sanitizeRefs(state *store.State, updated store.Subscription) bool {
	nodeExists := func(ref domain.NodeRef) bool {
		return slices.ContainsFunc(updated.Nodes, func(n domain.Node) bool { return n.ID == ref.NodeID })
	}
	status := c.conn.Status()
	for _, ref := range []*domain.NodeRef{&state.Active, &state.Last} {
		if ref.SubscriptionID == updated.ID && ref.NodeID != "" && !nodeExists(*ref) {
			*ref = domain.NodeRef{}
		}
	}
	if state.Pending != nil && state.Pending.Ref.SubscriptionID == updated.ID && !nodeExists(state.Pending.Ref) {
		state.Pending = nil
	}
	return status.Connected && status.NodeRef.SubscriptionID == updated.ID && !nodeExists(status.NodeRef)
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
			index := slices.IndexFunc(c.state.Subscriptions, func(sub store.Subscription) bool { return sub.ID == id })
			if index < 0 {
				c.stMu.Unlock()
				return fmt.Errorf("subscription not found: %s", id)
			}
			jobCtx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
			call = &refreshCall{ctx: jobCtx, cancel: cancel, done: make(chan struct{})}
			c.refreshes[id] = call
			c.publishLocked()
			go c.runRefresh(call, c.state.Subscriptions[index])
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
	sub, err = c.subs.Refresh(call.ctx, sub)
	if err != nil {
		return
	}
	change, err := c.begin(call.ctx, true, func(ctx context.Context) error {
		next := c.current()
		index := slices.IndexFunc(next.Subscriptions, func(current store.Subscription) bool { return current.ID == sub.ID })
		if index < 0 {
			return fmt.Errorf("subscription not found: %s", sub.ID)
		}
		assign(sub.Nodes, next.Subscriptions[index].Nodes)
		next.Subscriptions[index] = sub
		dropConn := c.sanitizeRefs(&next, sub)
		if err := c.commit(next); err != nil {
			return err
		}
		ctx = context.WithoutCancel(ctx)
		if dropConn {
			return c.external(func() error { return c.conn.Disconnect(ctx) })
		}
		if status := c.conn.Status(); status.Connected && status.NodeRef.SubscriptionID == sub.ID {
			node, ref, err := find(next.Subscriptions, status.NodeRef)
			if err != nil {
				return err
			}
			return c.external(func() error { return c.conn.Apply(ctx, node, ref, next.Settings, status.Tun) })
		}
		return nil
	})
	if err == nil {
		<-change.done
		err = change.err
	}
}
