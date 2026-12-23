package core

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/ipc"
)

type changeCall struct {
	done       chan struct{}
	prevState  store.State
	prevStatus ipc.Status
	err        error
}

var errChanging = errors.New("state change in progress")

func (c *Core) change(ctx context.Context, action func(context.Context) error) error {
	return c.serialize(ctx, func(ctx context.Context) error {
		if err := c.drainProbes(ctx); err != nil {
			return err
		}
		return action(ctx)
	})
}

func (c *Core) serialize(ctx context.Context, action func(context.Context) error) error {
	ctx, cancel := c.context(ctx)
	defer cancel()
	call, err := c.begin(ctx, false, action)
	if err != nil {
		return err
	}
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Core) context(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, ipc.Timeout)
	stop := context.AfterFunc(c.ctx, cancel)
	if c.ctx.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

func (c *Core) lockChange(ctx context.Context, wait bool) error {
	for {
		c.opMu.Lock()
		if err := cmp.Or(c.ctx.Err(), ctx.Err()); err != nil {
			c.opMu.Unlock()
			return err
		}
		if c.changing == nil {
			return nil
		}
		done := c.changing.done
		c.opMu.Unlock()
		if !wait {
			return errChanging
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *Core) begin(ctx context.Context, wait bool, action func(context.Context) error) (*changeCall, error) {
	if err := c.lockChange(ctx, wait); err != nil {
		return nil, err
	}
	c.stMu.Lock()
	call := &changeCall{done: make(chan struct{}), prevState: c.state, prevStatus: c.conn.Status()}
	c.changing = call
	c.stMu.Unlock()
	timer := time.AfterFunc(ipc.Poll, func() {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		if c.changing == call {
			c.publishLocked()
		}
	})
	go func() {
		call.err = cmp.Or(c.ctx.Err(), ctx.Err())
		if call.err == nil {
			call.err = action(ctx)
		}
		timer.Stop()
		c.stMu.Lock()
		c.changing = nil
		c.publishLocked()
		c.pruneProbes()
		c.stMu.Unlock()
		close(call.done)
		c.opMu.Unlock()
	}()
	return call, nil
}

func (c *Core) drainProbes(ctx context.Context) error {
	c.stMu.Lock()
	if err := ctx.Err(); err != nil {
		c.stMu.Unlock()
		return err
	}
	probes := c.cancelProbes()
	c.stMu.Unlock()
	if len(probes) == 0 {
		return nil
	}
	return c.external(func() error {
		for probe := range probes {
			select {
			case <-probe.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return cmp.Or(c.ctx.Err(), ctx.Err())
	})
}

func (c *Core) external(action func() error) error {
	c.opMu.Unlock()
	err := action()
	c.opMu.Lock()
	return err
}
