package core

import (
	"cmp"
	"context"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/ipc"
)

type changeCall struct {
	done       chan struct{}
	prevState  store.State
	prevStatus ipc.Status
}

func (c *Core) operationContext(ctx context.Context) (context.Context, context.CancelFunc) {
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

func (c *Core) change(ctx context.Context, action func(context.Context) error) error {
	ctx, cancel := c.operationContext(ctx)
	defer cancel()
	return c.update(ctx, action)
}

func (c *Core) update(ctx context.Context, action func(context.Context) error) error {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	if err := c.waitWriterLocked(ctx); err != nil {
		return err
	}
	defer c.publishLocked()
	return c.writeLocked(ctx, action)
}

func (c *Core) waitWriterLocked(ctx context.Context) error {
	for c.changing != nil && ctx.Err() == nil {
		done := c.changing.done
		c.stMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		c.stMu.Lock()
	}
	return cmp.Or(c.ctx.Err(), ctx.Err())
}

// caller publishes the result under stMu
func (c *Core) writeLocked(ctx context.Context, action func(context.Context) error) error {
	snapshot := *c.snapshot.Load()
	snapshot.Status.Busy = true
	c.changing = &changeCall{done: make(chan struct{}), prevState: c.state, prevStatus: snapshot.Status}
	c.work.Add(1)
	c.notifyLocked(&snapshot)
	c.stMu.Unlock()
	defer func() {
		c.stMu.Lock()
		close(c.changing.done)
		c.changing = nil
		c.work.Done()
	}()
	return action(ctx)
}
