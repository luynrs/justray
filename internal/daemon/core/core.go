package core

import (
	"context"
	"fmt"
	"maps"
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
	// op always before st, no i/o under st mutex
	opMu    sync.Mutex
	stMu    sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	store   store.Disk
	state   store.State
	probes  map[domain.NodeRef]engine.Result
	probing map[domain.NodeRef]*probeNode
	conn    *connection.Service
	subs    *subscription.Service

	refreshes map[string]*refreshCall
	changing  *changeCall
	restart   chan struct{}

	snapshot atomic.Pointer[ipc.Snapshot]
	watchers map[chan ipc.Snapshot]struct{}
}

func New(ctx context.Context, st store.Disk, conn *connection.Service, subs *subscription.Service) (*Core, error) {
	state, err := st.Load()
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}
	state.Settings, err = state.Settings.Normalize()
	if err != nil {
		return nil, fmt.Errorf("normalize settings: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	c := &Core{
		ctx: ctx, cancel: cancel,
		store: st, state: state, conn: conn, subs: subs,
		probes:    map[domain.NodeRef]engine.Result{},
		probing:   map[domain.NodeRef]*probeNode{},
		refreshes: map[string]*refreshCall{},
		watchers:  map[chan ipc.Snapshot]struct{}{},
		restart:   make(chan struct{}, 1),
	}
	c.opMu.Lock()
	c.state.Settings.Autostart, err = c.autostart(ctx, "")
	c.opMu.Unlock()
	if err != nil {
		log.Warn("cannot read autostart status: ", err)
	}
	c.publish()
	return c, nil
}

func (c *Core) Shutdown() {
	c.cancel()
	c.stMu.Lock()
	probes := c.cancelProbes()
	refreshes := slices.Collect(maps.Values(c.refreshes))
	c.stMu.Unlock()
	for probe := range probes {
		<-probe.done
	}
	for _, r := range refreshes {
		<-r.done
	}

	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.changing != nil {
		finished := c.changing.done
		c.opMu.Unlock()
		<-finished
		c.opMu.Lock()
	}
	c.conn.Shutdown()
	c.publish()
}

func (c *Core) current() store.State {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	state := c.state
	state.Subscriptions = slices.Clone(state.Subscriptions)
	state.Collapsed = slices.Clone(state.Collapsed)
	state.Settings = state.Settings.Clone()
	return state
}

func (c *Core) commit(state store.State, stale ...domain.NodeRef) error {
	if err := c.store.SaveState(state); err != nil {
		return err
	}
	c.stMu.Lock()
	c.state = state
	for _, ref := range stale {
		delete(c.probes, ref)
		if node := c.probing[ref]; node != nil {
			c.finishProbe(node)
			node.err = context.Canceled
			close(node.done)
		}
	}
	if c.changing == nil {
		c.publishLocked()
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
