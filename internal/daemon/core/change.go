package core

import (
	"context"
	"errors"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/ipc"
)

type changeCall struct {
	done   chan struct{}
	before ipc.Status
	state  store.State
	err    error
}

var errChanging = errors.New("state change in progress")

func (c *Core) change(ctx context.Context, wait bool, action func(context.Context) error) error {
	ctx, cancel := c.context(ctx)
	defer cancel()
	call, err := c.begin(ctx, wait, action)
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

func (c *Core) begin(ctx context.Context, wait bool, action func(context.Context) error) (*changeCall, error) {
	for {
		c.opMu.Lock()
		if err := ctx.Err(); err != nil {
			c.opMu.Unlock()
			return nil, err
		}
		if err := c.ctx.Err(); err != nil {
			c.opMu.Unlock()
			return nil, err
		}
		if c.changing == nil {
			break
		}
		done := c.changing.done
		c.opMu.Unlock()
		if !wait {
			return nil, errChanging
		}
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	call := &changeCall{done: make(chan struct{}), before: c.conn.Status(), state: c.current()}
	c.stMu.Lock()
	c.changing = call
	var probes []*probeCall
	for _, probe := range c.probing {
		probe.cancel()
		probes = append(probes, probe)
	}
	c.stMu.Unlock()
	c.opMu.Unlock()
	timer := time.AfterFunc(50*time.Millisecond, func() {
		c.stMu.Lock()
		defer c.stMu.Unlock()
		if c.changing == call {
			c.publishLocked()
		}
	})
	go func() {
		for _, probe := range probes {
			select {
			case <-probe.done:
			case <-ctx.Done():
			}
		}
		c.opMu.Lock()
		if call.err = c.ctx.Err(); call.err == nil {
			call.err = ctx.Err()
		}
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

func (c *Core) external(action func() error) error {
	c.opMu.Unlock()
	err := action()
	c.opMu.Lock()
	return err
}
