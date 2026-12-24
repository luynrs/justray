package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func (c *Core) Restore() error {
	return c.change(c.ctx, func(ctx context.Context) error {
		state := c.current()
		var restoreErr error
		if pending := state.Pending; pending != nil {
			ref, err := c.restoreSaved(ctx, state, pending.Ref, pending.Tun)
			if errors.Is(err, ipc.ErrElevate) {
				return err
			}
			restoreErr = err
			if err == nil && ref.NodeID != "" {
				state.Active, state.Last, state.Tun = ref, ref, pending.Tun
			}
			state.Pending = nil
			if err := c.commit(state); err != nil {
				return err
			}
		}
		if state.Settings.Autostart == "on" && !c.conn.Status().Connected {
			_, err := c.restoreSaved(ctx, state, state.Active, state.Tun)
			if errors.Is(err, ipc.ErrElevate) {
				return err
			}
			restoreErr = errors.Join(restoreErr, err)
		}
		if restoreErr != nil {
			c.conn.SetError(restoreErr)
		}
		return nil
	})
}

func (c *Core) RestoreFailed(err error) {
	_ = c.change(c.ctx, func(ctx context.Context) error {
		state := c.current()
		if state.Pending != nil {
			state.Pending = nil
			err = errors.Join(err, c.commit(state))
			if !state.Tun {
				_, restoreErr := c.restoreSaved(ctx, state, state.Active, false)
				err = errors.Join(err, restoreErr)
			}
		}
		c.conn.SetError(err)
		return nil
	})
}

func (c *Core) restoreSaved(ctx context.Context, state store.State, saved domain.NodeRef, tun bool) (domain.NodeRef, error) {
	node, ref, err := find(state.Subscriptions, saved)
	if err != nil {
		if saved.NodeID != "" {
			log.Warn("cannot restore saved node ", saved.NodeID, ": ", err)
		}
		return domain.NodeRef{}, nil
	}
	return ref, c.external(func() error { return c.conn.Connect(ctx, node, ref, state.Settings, tun) })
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
	ctx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
	defer cancel()
	if err := c.lockChange(ctx, true); err != nil {
		return
	}
	defer c.opMu.Unlock()
	if c.state.Pending == request.Pending {
		select {
		case c.restart <- struct{}{}:
		default:
		}
	}
}

func (c *Core) connectionState() (store.State, ipc.Status) {
	state := c.current()
	status := c.conn.Status()
	if status.Connected {
		state.Active, state.Last, state.Tun = status.NodeRef, status.NodeRef, status.Tun
	}
	state.Pending = nil
	return state, status
}

func (c *Core) Connect(ctx context.Context, nodeID, subID string, mode *bool) error {
	return c.change(ctx, func(ctx context.Context) error {
		prev, status := c.connectionState()
		node, ref, err := find(prev.Subscriptions, domain.NodeRef{SubscriptionID: subID, NodeID: nodeID})
		if err != nil {
			return err
		}
		if err := c.drainProbes(ctx); err != nil {
			return err
		}
		next := prev
		next.Active, next.Last = ref, ref
		if mode != nil {
			next.Tun = *mode
		}
		err = c.external(func() error { return c.conn.Connect(ctx, node, ref, next.Settings, next.Tun) })
		return c.finishConnection(ctx, prev, next, status, err)
	})
}

func (c *Core) Disconnect(ctx context.Context) error {
	return c.change(ctx, func(ctx context.Context) error {
		next := c.current()
		next.Active = domain.NodeRef{}
		next.Pending = nil
		return c.finishDisconnect(ctx, next)
	})
}

func (c *Core) finishDisconnect(ctx context.Context, next store.State, stale ...domain.NodeRef) error {
	if err := c.commit(next, stale...); err != nil {
		return err
	}
	if !c.conn.Status().Connected {
		c.conn.SetError(nil)
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if err := c.drainProbes(ctx); err != nil {
		return err
	}
	return c.external(func() error { return c.conn.Disconnect(ctx) })
}

func (c *Core) SetTun(ctx context.Context, enable bool) error {
	return c.change(ctx, func(ctx context.Context) error {
		prev, status := c.connectionState()
		next := prev
		next.Tun = enable
		if !status.Connected || status.Tun == enable {
			return c.finishConnection(ctx, prev, next, status, nil)
		}
		node, ref, err := find(next.Subscriptions, status.NodeRef)
		if err != nil {
			return err
		}
		if err := c.drainProbes(ctx); err != nil {
			return err
		}
		err = c.external(func() error { return c.conn.Apply(ctx, node, ref, next.Settings, enable) })
		return c.finishConnection(ctx, prev, next, status, err)
	})
}

func (c *Core) apply(ctx context.Context, node domain.Node, status ipc.Status, settings domain.Settings) error {
	return c.external(func() error { return c.conn.Apply(ctx, node, status.NodeRef, settings, status.Tun) })
}

func (c *Core) finishConnection(ctx context.Context, prev, next store.State, status ipc.Status, err error) error {
	err = cmp.Or(ctx.Err(), err)
	switch {
	case err == nil:
		if err = c.commit(next); err == nil {
			c.conn.SetError(nil)
			return nil
		}
	case errors.Is(err, ipc.ErrElevate):
		prev.Pending = &store.Pending{Ref: next.Active, Tun: next.Tun}
		if err = c.commit(prev); err == nil {
			c.conn.SetError(nil)
			return &elevationRequest{prev.Pending}
		}
	default:
		err = rollbackError(err, "roll back state", c.commit(prev))
	}
	return c.restoreError(err, c.restore(ctx, prev, status))
}

func (c *Core) restoreError(err, cause error) error {
	if cause == nil {
		return err
	}
	c.conn.SetError(cause)
	return fmt.Errorf("%w; cannot restore connection: %w", err, cause)
}

func (c *Core) restore(ctx context.Context, state store.State, prev ipc.Status) error {
	next := c.conn.Status()
	if prev.Connected == next.Connected && prev.NodeRef == next.NodeRef && prev.Tun == next.Tun {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if !prev.Connected {
		return c.external(func() error { return c.conn.Disconnect(ctx) })
	}
	node, ref, err := find(state.Subscriptions, prev.NodeRef)
	if err != nil {
		return err
	}
	return c.external(func() error { return c.conn.Connect(ctx, node, ref, state.Settings, prev.Tun) })
}

func find(subs []store.Subscription, target domain.NodeRef) (domain.Node, domain.NodeRef, error) {
	if target.NodeID == "" {
		return domain.Node{}, domain.NodeRef{}, errors.New("node not found")
	}
	var node domain.Node
	var ref domain.NodeRef
	for _, sub := range subs {
		if target.SubscriptionID != "" && sub.ID != target.SubscriptionID {
			continue
		}
		for _, n := range sub.Nodes {
			if !strings.HasPrefix(n.ID, target.NodeID) {
				continue
			}
			match := domain.NodeRef{SubscriptionID: sub.ID, NodeID: n.ID}
			if ref.NodeID != "" && ref != match {
				return domain.Node{}, domain.NodeRef{}, fmt.Errorf("ambiguous node ID: %s", target.NodeID)
			}
			node, ref = n, match
		}
	}
	if ref.NodeID == "" {
		return domain.Node{}, domain.NodeRef{}, fmt.Errorf("node not found: %s", target.NodeID)
	}
	return node, ref, nil
}
