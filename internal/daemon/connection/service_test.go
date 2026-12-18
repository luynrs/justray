package connection

import (
	"context"
	"errors"
	"testing"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
)

type fakeEngine struct {
	startErr, tunErr, closeErr error
	closeCalls                 int
	stopped                    bool
	applying, stopping         func()
}

func (f *fakeEngine) Apply(_ context.Context, spec engine.Spec) error {
	if f.applying != nil {
		f.applying()
	}
	err := f.startErr
	if spec.Tun {
		err = f.tunErr
	}
	if err == nil {
		f.stopped = false
	}
	return err
}

func (f *fakeEngine) Stop() error {
	if f.stopping != nil {
		f.stopping()
	}
	f.closeCalls++
	f.stopped = true
	return f.closeErr
}

func (f *fakeEngine) Running() bool { return !f.stopped && f.startErr == nil }

func (f *fakeEngine) Probe(context.Context, []domain.Node, domain.Settings, func(int, engine.Result)) error {
	return errors.New("unexpected probe")
}

func testService(t *testing.T, eng engine.Engine) *Service {
	t.Helper()
	return New(t.Context(), t.TempDir(), func(context.Context, string) engine.Engine { return eng })
}

func TestStartFailure(t *testing.T) {
	eng := &fakeEngine{startErr: errors.New("start failed")}
	s := testService(t, eng)
	settings, _ := domain.Settings{}.Normalize()
	if err := s.apply(t.Context(), domain.Node{ID: "node"}, domain.NodeRef{NodeID: "node"}, settings, false, true); err == nil || eng.closeCalls != 1 {
		t.Fatalf("start err=%v closeCalls=%d", err, eng.closeCalls)
	}
}

func TestStopError(t *testing.T) {
	eng := &fakeEngine{closeErr: errors.New("close failed")}
	s := testService(t, eng)
	if err := s.stop(); err == nil || eng.Running() || s.Status().Connected {
		t.Fatalf("stop err=%v running=%v status=%+v", err, eng.Running(), s.Status())
	}
}

func TestSetTunFailure(t *testing.T) {
	s := testService(t, &fakeEngine{tunErr: errors.New("tun failed")})
	settings, _ := domain.Settings{}.Normalize()
	if err := s.Apply(context.Background(), domain.Node{ID: "n1"}, domain.NodeRef{NodeID: "n1"}, settings, true); err == nil || s.Status().Tun {
		t.Fatalf("Apply err=%v status=%+v", err, s.Status())
	}
}

func TestShutdown(t *testing.T) {
	eng := &fakeEngine{}
	s := testService(t, eng)
	s.Shutdown()
	if eng.closeCalls != 1 {
		t.Fatalf("Shutdown calls=%d", eng.closeCalls)
	}
}
