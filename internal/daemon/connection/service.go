package connection

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
)

type Service struct {
	ctx     context.Context
	logPath string

	mu     sync.RWMutex
	eng    engine.Engine
	status atomic.Pointer[ipc.Status]
}

func New(ctx context.Context, dir string, newEngine func(context.Context, string) engine.Engine) *Service {
	if newEngine == nil {
		newEngine = engine.New
	}
	path := ipc.EngineLog(dir)
	return &Service{ctx: ctx, logPath: path, eng: newEngine(ctx, path)}
}

func (s *Service) Connect(ctx context.Context, n domain.Node, ref domain.NodeRef, settings domain.Settings, tun bool) error {
	return s.apply(ctx, n, ref, settings, tun, true)
}

func (s *Service) Apply(ctx context.Context, n domain.Node, ref domain.NodeRef, settings domain.Settings, tun bool) error {
	return s.apply(ctx, n, ref, settings, tun, false)
}

func (s *Service) Disconnect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := s.Status().NodeName
	if err := s.stop(); err != nil {
		return err
	}
	if name != "" {
		log.Info("disconnected from ", name)
	}
	return nil
}

func (s *Service) Restore(n domain.Node, ref domain.NodeRef, settings domain.Settings, tun bool) error {
	err := s.apply(s.ctx, n, ref, settings, tun, true)
	if errors.Is(err, ipc.ErrElevate) {
		log.Info("restoring TUN requires elevation")
		return err
	}
	if err != nil {
		s.SetError(err)
	}
	return err
}

func (s *Service) SetError(err error) {
	status := s.Status()
	status.Error = ""
	if err != nil {
		log.Error("cannot restore connection: ", err)
		status.Error = err.Error()
	}
	s.status.Store(&status)
}

func (s *Service) Probe(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, engine.Result)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.eng.Probe(ctx, nodes, settings, onResult)
}

func (s *Service) Shutdown() {
	if err := s.stop(); err != nil {
		log.Error("cannot stop engine: ", err)
	}
}

func (s *Service) Status() ipc.Status {
	if st := s.status.Load(); st != nil {
		return *st
	}
	return ipc.Status{}
}

func (s *Service) apply(ctx context.Context, n domain.Node, ref domain.NodeRef, settings domain.Settings, tun, resetStarted bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.TLS != nil && n.TLS.Insecure {
		return errors.New("insecure TLS is not supported")
	}

	previous := s.Status()
	started := previous.StartedAt
	creating := !s.eng.Running()

	if creating {
		if err := ipc.ClearLog(s.logPath); err != nil {
			log.Warn("cannot clear engine log: ", err)
		}
	}
	if err := s.eng.Apply(ctx, engine.Spec{Node: n, Settings: settings, Tun: tun}); err != nil {
		if creating {
			err = errors.Join(err, s.eng.Stop())
		}
		if !s.eng.Running() {
			s.status.Store(nil)
		}
		if tun && elevate.Needed(err) {
			return ipc.ErrElevate
		}
		return err
	}

	if resetStarted || started.IsZero() {
		started = time.Now()
	}
	s.status.Store(&ipc.Status{Connected: true, NodeRef: ref, NodeName: n.Name, StartedAt: started, Tun: tun, Port: settings.Port})
	if previous.NodeRef != ref || resetStarted {
		log.Info("connected to ", n.Name, " (", outbound.ProtocolName(n), ", ", domain.ServerAddress(n.Server, n.Port), ")")
	}
	return nil
}

func (s *Service) stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Store(nil)
	return s.eng.Stop()
}
