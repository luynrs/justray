package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func (c *Core) Restore() error {
	return c.change(c.ctx, false, func(ctx context.Context) error {
		state := c.current()
		if state.Pending != nil {
			if node, ref, err := find(state.Subscriptions, state.Pending.Ref); err == nil {
				if err := c.external(func() error { return c.conn.Restore(node, ref, state.Settings, state.Pending.Tun) }); errors.Is(err, ipc.ErrElevate) {
					return err
				}
				if status := c.conn.Status(); status.Connected && status.NodeRef == ref && status.Tun == state.Pending.Tun {
					state.Active, state.Last, state.Tun = ref, ref, state.Pending.Tun
				}
			}
			state.Pending = nil
			state.Collapsed = c.current().Collapsed
			if err := c.commit(state); err != nil {
				return err
			}
		}
		status := c.conn.Status()
		if state.Settings.Autostart == "on" && !status.Connected && status.Error == "" && state.Active.NodeID != "" {
			if node, ref, err := find(state.Subscriptions, state.Active); err == nil {
				if err := c.external(func() error { return c.conn.Restore(node, ref, state.Settings, state.Tun) }); errors.Is(err, ipc.ErrElevate) {
					return err
				}
			}
		}
		return nil
	})
}

func (c *Core) RestoreFailed(err error) {
	_ = c.change(c.ctx, false, func(context.Context) error {
		state := c.current()
		if state.Pending != nil {
			state.Pending = nil
			err = errors.Join(err, c.commit(state))
			if !state.Tun && state.Active.NodeID != "" {
				if node, ref, findErr := find(state.Subscriptions, state.Active); findErr == nil {
					err = errors.Join(err, c.external(func() error { return c.conn.Restore(node, ref, state.Settings, false) }))
				}
			}
		}
		c.conn.SetError(err)
		return nil
	})
}

func (c *Core) RestartRequested() <-chan struct{} { return c.restart }

type elevationRequest struct{ *store.Pending }

func (*elevationRequest) Error() string { return ipc.ErrElevate.Error() }
func (*elevationRequest) Unwrap() error { return ipc.ErrElevate }

func (c *Core) RequestRestart(err error) {
	request, ok := err.(*elevationRequest)
	if !ok {
		return
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
	defer cancel()
	for c.changing != nil {
		done := c.changing.done
		c.opMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			c.opMu.Lock()
			return
		}
		c.opMu.Lock()
	}
	if ctx.Err() != nil {
		return
	}
	if c.current().Pending == request.Pending {
		select {
		case c.restart <- struct{}{}:
		default:
		}
	}
}

func (c *Core) Connect(ctx context.Context, nodeID, subID string, mode *bool) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		previous := c.current()
		before := c.conn.Status()
		if before.Connected {
			previous.Active, previous.Last, previous.Tun = before.NodeRef, before.NodeRef, before.Tun
		}
		previous.Pending = nil
		next := previous
		node, ref, err := find(next.Subscriptions, domain.NodeRef{SubscriptionID: subID, NodeID: nodeID})
		if err != nil {
			return err
		}
		next.Active, next.Last = ref, ref
		if mode != nil {
			next.Tun = *mode
		}
		return c.finishConnection(ctx, previous, next, before, c.external(func() error { return c.conn.Connect(ctx, node, ref, next.Settings, next.Tun) }))
	})
}

func (c *Core) Disconnect(ctx context.Context) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		next := c.current()
		next.Active = domain.NodeRef{}
		next.Pending = nil
		return c.finishDisconnect(ctx, next, true)
	})
}

func (c *Core) finishDisconnect(ctx context.Context, next store.State, dropConn bool) error {
	if err := c.commit(next); err != nil {
		return err
	}
	if dropConn {
		return c.external(func() error { return c.conn.Disconnect(context.WithoutCancel(ctx)) })
	}
	return nil
}

func (c *Core) SetTun(ctx context.Context, enable bool) error {
	return c.change(ctx, false, func(ctx context.Context) error {
		previous := c.current()
		before := c.conn.Status()
		if before.Connected {
			previous.Active, previous.Last, previous.Tun = before.NodeRef, before.NodeRef, before.Tun
		}
		previous.Pending = nil
		next := previous
		next.Tun = enable
		var applyErr error
		if before.Connected && before.Tun != enable {
			node, ref, err := find(next.Subscriptions, before.NodeRef)
			if err != nil {
				return err
			}
			applyErr = c.external(func() error { return c.conn.Apply(ctx, node, ref, next.Settings, enable) })
		}
		return c.finishConnection(ctx, previous, next, before, applyErr)
	})
}

func (c *Core) finishConnection(ctx context.Context, previous, next store.State, before ipc.Status, err error) error {
	previous.Collapsed = c.current().Collapsed
	next.Collapsed = previous.Collapsed
	if cancellation := ctx.Err(); cancellation != nil {
		err = cancellation
	}
	switch {
	case err == nil:
		if saveErr := c.commit(next); saveErr != nil {
			err = errors.Join(saveErr, c.restore(ctx, previous, before))
		}
	case errors.Is(err, ipc.ErrElevate):
		previous.Pending = &store.Pending{Ref: next.Active, Tun: next.Tun}
		if saveErr := c.commit(previous); saveErr != nil {
			err = errors.Join(saveErr, c.restore(ctx, previous, before))
		} else {
			err = &elevationRequest{previous.Pending}
		}
	default:
		saveErr := c.commit(previous)
		err = errors.Join(err, saveErr, c.restore(ctx, previous, before))
	}
	if err == nil || errors.Is(err, ipc.ErrElevate) {
		c.conn.SetError(nil)
	}
	return err
}

func (c *Core) restore(ctx context.Context, state store.State, before ipc.Status) error {
	status := c.conn.Status()
	if status.Connected == before.Connected && status.NodeRef == before.NodeRef && status.Tun == before.Tun {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if !before.Connected {
		return c.external(func() error { return c.conn.Disconnect(ctx) })
	}
	node, ref, err := find(state.Subscriptions, before.NodeRef)
	if err != nil {
		return err
	}
	return c.external(func() error { return c.conn.Connect(ctx, node, ref, state.Settings, before.Tun) })
}

func find(subs []store.Subscription, query domain.NodeRef) (domain.Node, domain.NodeRef, error) {
	if query.NodeID == "" {
		return domain.Node{}, domain.NodeRef{}, errors.New("node not found")
	}
	var node domain.Node
	var ref domain.NodeRef
	for _, sub := range subs {
		if query.SubscriptionID != "" && sub.ID != query.SubscriptionID {
			continue
		}
		for _, n := range sub.Nodes {
			if !strings.HasPrefix(n.ID, query.NodeID) {
				continue
			}
			if ref.NodeID != "" && ref != (domain.NodeRef{SubscriptionID: sub.ID, NodeID: n.ID}) {
				return domain.Node{}, domain.NodeRef{}, fmt.Errorf("ambiguous node ID: %s", query.NodeID)
			}
			node, ref = n, domain.NodeRef{SubscriptionID: sub.ID, NodeID: n.ID}
		}
	}
	if ref.NodeID == "" {
		return domain.Node{}, domain.NodeRef{}, fmt.Errorf("node not found: %s", query.NodeID)
	}
	return node, ref, nil
}
