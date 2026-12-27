package core

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
)

type Core struct {
	// no i/o under stMu
	stMu    sync.Mutex
	work    sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
	store   *store.DB
	state   store.State
	probes  map[domain.NodeRef]engine.Result
	probing map[domain.NodeRef]*probeNode
	conn    *connection.Service
	subs    *subscription.Service

	refreshes map[string]*refreshCall
	changing  *changeCall

	snapshot atomic.Pointer[ipc.Snapshot]
	watchers map[chan ipc.Snapshot]struct{}
}

func New(ctx context.Context, st *store.DB, conn *connection.Service, subs *subscription.Service) (*Core, error) {
	state, err := st.Load()
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	c := &Core{
		ctx: ctx, cancel: cancel,
		store: st, state: state, conn: conn, subs: subs,
		probes:    map[domain.NodeRef]engine.Result{},
		probing:   map[domain.NodeRef]*probeNode{},
		refreshes: map[string]*refreshCall{},
		watchers:  map[chan ipc.Snapshot]struct{}{},
	}
	c.state.Settings.Autostart, err = systemAutostart(ctx, "")
	if err != nil {
		log.Warn("cannot read autostart status: ", err)
	}
	c.publish()
	return c, nil
}

func (c *Core) Shutdown() {
	// work registration and cancellation share stMu
	c.stMu.Lock()
	c.cancel()
	c.stMu.Unlock()
	c.work.Wait()
	c.conn.Shutdown()
	c.publish()
}

func (c *Core) editableState() store.State {
	state := c.state
	state.Subscriptions = slices.Clone(state.Subscriptions)
	return state
}

func (c *Core) commitSubscription(state store.State, id string, stale []domain.NodeRef) error {
	if err := c.store.SaveSubscriptions(state, id); err != nil {
		return err
	}
	c.stMu.Lock()
	if call := c.refreshes[id]; call != nil && len(state.Subscriptions) < len(c.state.Subscriptions) {
		call.cancel()
		delete(c.refreshes, id)
	}
	c.state = state
	for _, ref := range stale {
		delete(c.probes, ref)
		if node := c.probing[ref]; node != nil {
			c.finishProbe(node)
			node.err = context.Canceled
			close(node.done)
		}
	}
	c.stMu.Unlock()
	return nil
}

func rollbackError(err error, action string, cause error) error {
	if cause == nil {
		return err
	}
	log.Error("cannot ", action, ": ", cause)
	return fmt.Errorf("%w; cannot %s: %w", err, action, cause)
}
