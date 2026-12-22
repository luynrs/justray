package engine

import (
	"cmp"
	"context"
	"io"
	"net"
	"sync/atomic"

	"github.com/sagernet/sing-box/adapter"
	boxendpoint "github.com/sagernet/sing-box/adapter/endpoint"
	boxoutbound "github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/interrupt"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"

	"github.com/luynrs/justray/internal/engine/outbound"
)

type nodeRuntime struct {
	adapter.Outbound
	ctx       context.Context
	scope     *adapter.Scope
	outbounds *boxoutbound.Manager
	endpoints *boxendpoint.Manager
	interrupt interrupt.Group
	refs      atomic.Int64
}

func newRuntime(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, config outbound.Config) (*nodeRuntime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	runtime := &nodeRuntime{
		ctx:       ctx,
		scope:     adapter.NewScope(context.WithoutCancel(ctx), logger),
		endpoints: boxendpoint.NewManager(logger, endpointReg),
	}
	runtime.outbounds = boxoutbound.NewManager(outboundReg, runtime.endpoints, tag)
	if err := runtime.init(service.ExtendContext(ctx), router, logger, config); err != nil {
		cancel()
		_ = runtime.scope.Close()
		return nil, err
	}
	runtime.refs.Store(1)
	runtime.scope.Add(func() error {
		runtime.interrupt.Interrupt(true)
		cancel()
		return nil
	})
	return runtime, nil
}

func (r *nodeRuntime) init(ctx context.Context, router adapter.Router, logger log.ContextLogger, config outbound.Config) error {
	service.MustRegister[adapter.EndpointManager](ctx, r.endpoints)
	service.MustRegister[adapter.OutboundManager](ctx, r.outbounds)
	if ep := config.Endpoint; ep != nil {
		if err := r.endpoints.Create(ctx, router, logger, ep.Tag, ep.Type, ep.Options); err != nil {
			return err
		}
	}
	for _, out := range config.Outbounds {
		if err := r.outbounds.Create(ctx, router, logger, out.Tag, out.Type, out.Options); err != nil {
			return err
		}
	}
	if err := r.outbounds.Initialize(nil); err != nil {
		return err
	}
	r.Outbound = r.outbounds.Default()
	return r.start(adapter.StartStateInitialize)
}

func (r *nodeRuntime) start(stages ...adapter.StartStage) error {
	for _, stage := range stages {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if err := r.scope.Start("outbound", r.outbounds, stage); err != nil {
			return err
		}
		if err := r.scope.Start("endpoint", r.endpoints, stage); err != nil {
			return err
		}
	}
	return r.ctx.Err()
}

func start(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, config outbound.Config) (*nodeRuntime, error) {
	runtime, err := newRuntime(ctx, router, logger, tag, config)
	if err != nil {
		return nil, err
	}
	if err = runtime.start(adapter.ListStartStages[1:]...); err != nil {
		_ = runtime.close()
		return nil, err
	}
	return runtime, nil
}

func (r *nodeRuntime) close() error {
	if r == nil {
		return nil
	}
	return r.scope.Close()
}

func (r *nodeRuntime) release() {
	if r.refs.Add(-1) == 0 {
		_ = r.close()
	}
}

func (r *nodeRuntime) All() []string { return []string{r.Tag()} }

func (r *nodeRuntime) Selected(string) adapter.Outbound {
	if r == nil {
		return nil
	}
	return r.Outbound
}

func (r *nodeRuntime) AttachConnection(c io.Closer) func() {
	r.refs.Add(1)
	remove := r.interrupt.Add(c, true)
	if r.scope.Context().Err() != nil {
		go r.interrupt.Interrupt(true)
	}
	return func() {
		remove()
		r.release()
	}
}

type proxyOutbound struct {
	boxoutbound.Adapter
	router  adapter.Router
	logger  log.ContextLogger
	config  outbound.Config
	current atomic.Pointer[nodeRuntime]
	retired interrupt.Group
}

func newProxy(_ context.Context, router adapter.Router, logger log.ContextLogger, tag string, config outbound.Config) (adapter.Outbound, error) {
	return &proxyOutbound{
		Adapter: boxoutbound.NewAdapter(C.TypeSelector, tag, nil, nil),
		router:  router,
		logger:  logger,
		config:  config,
	}, nil
}

func (p *proxyOutbound) Network() []string {
	if r := p.current.Load(); r != nil {
		return r.Network()
	}
	return nil
}

func (p *proxyOutbound) All() []string {
	if r := p.current.Load(); r != nil {
		return []string{r.Tag()}
	}
	return nil
}

func (p *proxyOutbound) Selected(string) adapter.Outbound {
	if r := p.current.Load(); r != nil {
		return r
	}
	return nil
}

func (*proxyOutbound) AttachConnection(io.Closer) func() { return func() {} }

func (p *proxyOutbound) DialContext(ctx context.Context, network string, dst M.Socksaddr) (net.Conn, error) {
	if r := p.current.Load(); r != nil {
		return r.DialContext(ctx, network, dst)
	}
	return nil, net.ErrClosed
}

func (p *proxyOutbound) ListenPacket(ctx context.Context, dst M.Socksaddr) (net.PacketConn, error) {
	if r := p.current.Load(); r != nil {
		return r.ListenPacket(ctx, dst)
	}
	return nil, net.ErrClosed
}

func (p *proxyOutbound) interrupt() {
	p.retired.Interrupt(true)
	if r := p.current.Load(); r != nil {
		r.interrupt.Interrupt(true)
	}
}

func (p *proxyOutbound) replace(next *nodeRuntime, keep bool) error {
	prev := p.current.Swap(next)
	if !keep || prev == nil {
		p.retired.Interrupt(true)
		return prev.close()
	}
	remove := p.retired.Add(prev.scope, true)
	prev.scope.Add(func() error { remove(); return nil })
	prev.release()
	return nil
}

func (p *proxyOutbound) swap(ctx, lifetime context.Context, config outbound.Config, keep bool) error {
	lifetime, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(ctx, cancel)
	next, err := start(lifetime, p.router, p.logger, outbound.Tag, config)
	if !stop() || err != nil {
		cancel()
		_ = next.close()
		return cmp.Or(ctx.Err(), err)
	}
	next.scope.Add(func() error { cancel(); return nil })
	_ = p.replace(next, keep)
	return nil
}

func (p *proxyOutbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	switch stage {
	case adapter.StartStateInitialize:
		runtime, err := newRuntime(scope.Context(), p.router, p.logger, outbound.Tag, p.config)
		if err != nil {
			return err
		}
		p.config = outbound.Config{}
		p.current.Store(runtime)
		scope.Add(func() error { return p.replace(nil, false) })
		return nil
	case adapter.StartStateStart:
		runtime := p.current.Load()
		if runtime == nil {
			return net.ErrClosed
		}
		return runtime.start(adapter.ListStartStages[1:]...)
	default:
		return nil
	}
}

func (p *proxyOutbound) InterfaceUpdated(ctx context.Context) {
	if listener, ok := p.current.Load().Selected("").(adapter.InterfaceUpdateListener); ok {
		listener.InterfaceUpdated(ctx)
	}
}

func (p *proxyOutbound) SetKeepIdleConnections(keep bool) {
	if keeper, ok := p.current.Load().Selected("").(adapter.IdleConnectionKeeper); ok {
		keeper.SetKeepIdleConnections(keep)
	}
}

func (p *proxyOutbound) CloseIdleConnections() {
	if keeper, ok := p.current.Load().Selected("").(adapter.IdleConnectionKeeper); ok {
		keeper.CloseIdleConnections()
	}
}
