package connection

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
)

type Service struct {
	logPath string

	engMu sync.RWMutex
	eng   engine.Engine

	statusMu sync.Mutex
	status   ipc.Status
}

func New(ctx context.Context, dir string, newEngine func(context.Context, string) engine.Engine) *Service {
	if newEngine == nil {
		newEngine = engine.New
	}
	path := ipc.EngineLog(dir)
	return &Service{logPath: path, eng: newEngine(ctx, path)}
}

func (s *Service) Disconnect() error {
	name := s.Status().NodeName
	if err := s.stop(); err != nil {
		return err
	}
	if name != "" {
		log.Info("disconnected from ", name)
	}
	return nil
}

func (s *Service) SetError(err error) {
	var message string
	if err != nil {
		log.Error("cannot restore connection: ", err)
		message = err.Error()
	}
	s.statusMu.Lock()
	s.status.Error = message
	s.statusMu.Unlock()
}

func (s *Service) Rename(ref domain.NodeRef, name string) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.status.NodeRef == ref {
		s.status.NodeName = name
	}
}

func (s *Service) Probe(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, engine.Result)) error {
	s.engMu.RLock()
	defer s.engMu.RUnlock()
	return s.eng.Probe(ctx, nodes, settings, onResult)
}

func (s *Service) Shutdown() {
	if err := s.stop(); err != nil {
		log.Error("cannot stop engine: ", err)
	}
}

func (s *Service) Status() ipc.Status {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.status
}

func (s *Service) setStatus(status ipc.Status) {
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
}

func (s *Service) Apply(ctx context.Context, ref domain.NodeRef, spec engine.Spec, startedAt time.Time) error {
	s.engMu.Lock()
	defer s.engMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if spec.Node.TLS != nil && spec.Node.TLS.Insecure {
		return errors.New("insecure TLS is not supported")
	}

	creating := !s.eng.Running()
	if creating {
		if err := ipc.ClearLog(s.logPath); err != nil {
			log.Warn("cannot clear engine log: ", err)
		}
	}
	if err := s.eng.Apply(ctx, spec); err != nil {
		if creating {
			err = errors.Join(err, s.eng.Stop())
		}
		if !s.eng.Running() {
			s.setStatus(ipc.Status{})
		}
		if spec.Tun && elevate.Needed(err) {
			return ipc.ErrElevate
		}
		return err
	}

	if startedAt.IsZero() {
		startedAt = time.Now()
		log.Info("connected to ", spec.Node.Name, " (", outbound.ProtocolName(spec.Node), ", ", domain.ServerAddress(spec.Node.Server, spec.Node.Port), ")")
	}
	s.setStatus(ipc.Status{Connected: true, NodeRef: ref, NodeName: spec.Node.Name, StartedAt: startedAt, Tun: spec.Tun, Port: spec.Settings.Port})
	return nil
}

func (s *Service) stop() error {
	s.engMu.Lock()
	defer s.engMu.Unlock()
	s.setStatus(ipc.Status{})
	return s.eng.Stop()
}
