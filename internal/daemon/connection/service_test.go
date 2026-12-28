package connection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeEngine struct {
	startErr, closeErr error
	running            bool
	inspect            func()
}

func (f *fakeEngine) Apply(context.Context, engine.Spec) error {
	if f.inspect != nil {
		f.inspect()
	}
	f.running = f.startErr == nil
	return f.startErr
}
func (f *fakeEngine) Stop() error {
	if f.inspect != nil {
		f.inspect()
	}
	f.running = false
	return f.closeErr
}
func (f *fakeEngine) Running() bool { return f.running }
func (f *fakeEngine) Probe(context.Context, []domain.Node, domain.Settings, func(int, engine.Result)) error {
	return errors.New("unexpected probe")
}
func testService(t *testing.T, eng engine.Engine) *Service {
	t.Helper()
	return New(t.Context(), t.TempDir(), func(context.Context, string) engine.Engine { return eng })
}
func TestStartFailure(t *testing.T) {
	eng := &fakeEngine{startErr: errors.New("start failed"), closeErr: errors.New("cleanup failed")}
	s := testService(t, eng)
	err := s.Apply(t.Context(), domain.NodeRef{NodeID: "node"}, engine.Spec{Tun: true}, time.Time{})
	if !errors.Is(err, eng.startErr) || !errors.Is(err, eng.closeErr) || s.Status().Connected || s.Status().Tun {
		t.Fatalf("failed start: %v, status=%+v", err, s.Status())
	}
}
func TestStopError(t *testing.T) {
	eng := &fakeEngine{closeErr: errors.New("close failed")}
	s := testService(t, eng)
	must(t, s.Apply(t.Context(), domain.NodeRef{NodeID: "node"}, engine.Spec{}, time.Time{}))
	if err := s.Disconnect(); !errors.Is(err, eng.closeErr) || eng.Running() || s.Status().Connected {
		t.Fatalf("stop err=%v running=%v status=%+v", err, eng.Running(), s.Status())
	}
}
