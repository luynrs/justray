package engine

import (
	"context"
	"net"
	"sync"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/tun"
	"github.com/sagernet/sing/service"
)

type tunRuntime struct {
	inbound adapter.Inbound
	scope   *adapter.Scope
}

type managedTun struct {
	router  adapter.Router
	logger  log.ContextLogger
	tag     string
	options option.TunInboundOptions
	mu      sync.Mutex
	current *tunRuntime
}

func newTun(_ context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.TunInboundOptions) (adapter.Inbound, error) {
	return &managedTun{router: router, logger: logger, tag: tag, options: options}, nil
}

func (t *managedTun) Type() string { return C.TypeTun }
func (t *managedTun) Tag() string  { return t.tag }

func (t *managedTun) init(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if managed, loaded := service.FromContext[adapter.OutboundManager](ctx).Outbound(tagProxy); loaded {
		if runtime := managed.(*proxyOutbound).current.Load(); runtime != nil {
			ctx = service.ExtendContext(ctx)
			service.MustRegister[adapter.EndpointManager](ctx, runtime.endpoints)
		}
	}
	scope := adapter.NewScope(ctx, t.logger)
	in, err := tun.NewInbound(scope.Context(), t.router, t.logger, t.tag, t.options)
	if err == nil {
		err = in.Start(adapter.StartStateInitialize, scope)
	}
	if err != nil {
		_ = scope.Close()
		return err
	}
	t.current = &tunRuntime{inbound: in, scope: scope}
	return nil
}

func (t *managedTun) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage == adapter.StartStateInitialize {
		scope.Add(t.stop)
		return t.init(scope.Context())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.current
	if r == nil {
		return net.ErrClosed
	}
	return r.inbound.Start(stage, r.scope)
}

func (t *managedTun) stop() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.current; r != nil {
		t.current = nil
		return r.scope.Close()
	}
	return nil
}

func (t *managedTun) InterfaceUpdated(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil {
		return
	}
	if listener, ok := t.current.inbound.(adapter.InterfaceUpdateListener); ok {
		listener.InterfaceUpdated(ctx)
	}
}
