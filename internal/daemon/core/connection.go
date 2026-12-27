package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

func (c *Core) Restore(target domain.NodeRef, elevationErr error) error {
	session := c.state.Session
	if !session.Connected && target.NodeID == "" && elevationErr == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, ipc.Timeout)
	defer cancel()
	defer c.publish()

	err := elevationErr
	next := store.Session{Selected: target, Mode: store.Tun, Connected: true}
	if target.NodeID != "" && next != session {
		err = c.restore(ctx, next, time.Time{})
		if err == nil {
			if err = c.saveSession(next); err != nil {
				return errors.Join(err, c.conn.Disconnect())
			}
			return nil
		}
		if errors.Is(err, ipc.ErrElevate) {
			return &ElevationRequired{Target: target}
		}
	}
	if session.Connected && (elevationErr == nil || session.Mode == store.Proxy) {
		err = errors.Join(err, c.restore(ctx, session, time.Time{}))
		if errors.Is(err, ipc.ErrElevate) {
			return &ElevationRequired{Target: session.Selected}
		}
	}
	c.conn.SetError(err)
	return nil
}

func (c *Core) restore(ctx context.Context, session store.Session, started time.Time) error {
	node, ref, err := findNode(c.state.Subscriptions, session.Selected)
	if err != nil {
		return err
	}
	if ref != session.Selected {
		return fmt.Errorf("node not found: %q", session.Selected.NodeID)
	}
	spec := engine.Spec{Node: node, Settings: c.state.Settings, Tun: session.Mode == store.Tun}
	return c.conn.Apply(ctx, ref, spec, started)
}

type ElevationRequired struct{ Target domain.NodeRef }

func (*ElevationRequired) Error() string { return ipc.ErrElevate.Error() }
func (*ElevationRequired) Unwrap() error { return ipc.ErrElevate }

func connectionMode(tun bool) store.Mode {
	if tun {
		return store.Tun
	}
	return store.Proxy
}

func (c *Core) Connect(ctx context.Context, nodeID, subID string, tun *bool) error {
	return c.change(ctx, func(ctx context.Context) error {
		next := c.state
		next.Selected = domain.NodeRef{SubscriptionID: subID, NodeID: nodeID}
		next.Connected = true
		if tun != nil {
			next.Mode = connectionMode(*tun)
		}
		return c.applyConnection(ctx, &next, true, func() error { return c.saveSession(next.Session) })
	})
}

func (c *Core) Disconnect(ctx context.Context) (bool, error) {
	ctx, cancel := c.operationContext(ctx)
	defer cancel()
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if err := c.waitWriterLocked(ctx); err != nil {
		return false, err
	}
	next := c.state.Session
	if !next.Connected && c.conn.Status().Error == "" {
		return false, nil
	}
	changed := next.Connected
	next.Connected = false
	defer c.publishLocked()
	err := c.writeLocked(ctx, func(context.Context) error {
		if err := c.saveSession(next); err != nil {
			return err
		}
		return c.disconnect()
	})
	return changed && !c.state.Connected, err
}

func (c *Core) disconnect() error {
	if !c.conn.Status().Connected {
		c.conn.SetError(nil)
		return nil
	}
	c.cancelProbes()
	return c.conn.Disconnect()
}

func (c *Core) SetTun(ctx context.Context, enable bool) error {
	if s := c.snapshot.Load().Status; !s.Busy && s.Tun == enable && s.Error == "" {
		return cmp.Or(c.ctx.Err(), ctx.Err())
	}
	return c.change(ctx, func(ctx context.Context) error {
		next := c.state
		next.Mode = connectionMode(enable)
		if status := c.conn.Status(); status.Connected && status.Tun != enable {
			return c.applyConnection(ctx, &next, false, func() error { return c.saveSession(next.Session) })
		}
		err := c.saveSession(next.Session)
		if err == nil {
			c.conn.SetError(nil)
		}
		return err
	})
}

func (c *Core) saveSession(next store.Session) error {
	if c.state.Session == next {
		return nil
	}
	if err := c.store.SaveSession(next); err != nil {
		return err
	}
	c.stMu.Lock()
	c.state.Session = next
	c.stMu.Unlock()
	return nil
}

func (c *Core) applyConnection(ctx context.Context, next *store.State, connect bool, save func() error) error {
	node, ref, err := findNode(next.Subscriptions, next.Selected)
	if err != nil {
		return err
	}
	next.Selected = ref
	c.cancelProbes()
	var started time.Time
	if !connect {
		started = c.changing.prevStatus.StartedAt
	}
	spec := engine.Spec{Node: node, Settings: next.Settings, Tun: next.Mode == store.Tun}
	err = c.conn.Apply(ctx, ref, spec, started)
	err = cmp.Or(ctx.Err(), err)
	if errors.Is(err, ipc.ErrElevate) && (connect || next.Mode != c.state.Mode) {
		c.cancel()
		return &ElevationRequired{Target: next.Selected}
	}
	if err == nil {
		err = save()
	}
	if err == nil {
		return nil
	}
	var rollbackErr error
	if c.changing.prevStatus.Connected {
		rollbackErr = c.restore(context.WithoutCancel(ctx), c.state.Session, c.changing.prevStatus.StartedAt)
		if rollbackErr == nil {
			return err
		}
	}
	if c.conn.Status().Connected {
		rollbackErr = errors.Join(rollbackErr, c.conn.Disconnect())
	}
	if rollbackErr != nil {
		c.conn.SetError(rollbackErr)
		return fmt.Errorf("%w; cannot restore connection: %w", err, rollbackErr)
	}
	return err
}

func findNode(subscriptions []store.Subscription, target domain.NodeRef) (domain.Node, domain.NodeRef, error) {
	if target.NodeID == "" {
		return domain.Node{}, domain.NodeRef{}, errors.New("missing node ID")
	}
	var node *domain.Node
	var ref domain.NodeRef
	var ambiguous bool
	for _, sub := range subscriptions {
		if target.SubscriptionID != "" && sub.ID != target.SubscriptionID {
			continue
		}
		for i := range sub.Nodes {
			n := &sub.Nodes[i]
			switch {
			case n.ID == target.NodeID:
				ambiguous = ref.NodeID == target.NodeID
			case ref.NodeID == target.NodeID || !strings.HasPrefix(n.ID, target.NodeID):
				continue
			default:
				ambiguous = node != nil
			}
			node, ref = n, domain.NodeRef{SubscriptionID: sub.ID, NodeID: n.ID}
		}
	}
	if node == nil {
		return domain.Node{}, domain.NodeRef{}, fmt.Errorf("node not found: %q", target.NodeID)
	}
	if ambiguous {
		return domain.Node{}, domain.NodeRef{}, fmt.Errorf("ambiguous node ID: %s", target.NodeID)
	}
	return *node, ref, nil
}
