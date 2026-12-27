package connection

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
)

func TestApplyRequiresElevation(t *testing.T) {
	permission := errors.Join(os.ErrPermission, errors.New("operation not permitted"))
	if !elevate.Needed(permission) {
		t.Skip("requires a process without TUN privileges")
	}
	fake := &fakeEngine{startErr: permission}
	service := testService(t, fake)
	ref := domain.NodeRef{NodeID: "node"}
	spec := engine.Spec{Node: domain.Node{ID: ref.NodeID}, Tun: true}
	if err := service.Apply(t.Context(), ref, spec, time.Time{}); !errors.Is(err, ipc.ErrElevate) {
		t.Fatalf("expected elevation requirement, got %v", err)
	}
	if status := service.Status(); status.Connected {
		t.Fatalf("expected disconnected when TUN needs elevation, got status=%+v", status)
	}
}

func TestStatusOperations(t *testing.T) {
	fake := &fakeEngine{}
	service := testService(t, fake)
	var want ipc.Status
	check := func() {
		read := make(chan ipc.Status, 1)
		go func() { read <- service.Status() }()
		select {
		case got := <-read:
			if got != want {
				t.Fatalf("in-flight status: want %+v, got %+v", want, got)
			}
		case <-time.After(time.Second):
			t.Fatal("status read blocked on the engine")
		}
	}
	fake.inspect = check

	ref := domain.NodeRef{NodeID: "node"}
	spec := engine.Spec{Node: domain.Node{ID: ref.NodeID}, Settings: domain.Settings{Port: 1080}}
	want = service.Status()
	must(t, service.Apply(t.Context(), ref, spec, want.StartedAt))
	spec.Settings.Port = 1081
	want = service.Status()
	must(t, service.Apply(t.Context(), ref, spec, want.StartedAt))
	want = ipc.Status{}
	must(t, service.Disconnect())
}
