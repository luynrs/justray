package server

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
	"github.com/luynrs/justray/internal/platform/lock"
)

type Server struct {
	core *core.Core

	ctx        context.Context
	cancel     context.CancelCauseFunc
	slots      chan struct{}
	watchSlots chan struct{}
}

var ErrRunning = errors.New("another justrayd is already listening")

func New(ctx context.Context, app *core.Core) *Server {
	ctx, cancel := context.WithCancelCause(ctx)
	return &Server{
		core: app, ctx: ctx, cancel: cancel,
		slots: make(chan struct{}, 32), watchSlots: make(chan struct{}, 64),
	}
}

func Listen(socket string) (*net.UnixListener, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), ipc.Timeout)
	defer cancel()
	reservation, err := elevate.TakeReservation(socket + ".elevation.lock")
	if err != nil {
		return nil, nil, err
	}
	if reservation != nil {
		defer lock.Close(reservation)
	}
	reserve := reservation == nil && elevate.Needed(syscall.EPERM)
	acquire := func() (*os.File, error) {
		if reserve {
			file, err := lock.Acquire(socket + ".elevation.lock")
			if err != nil {
				return nil, err
			}
			defer lock.Close(file)
		}
		return lock.Acquire(socket + ".lock")
	}
	file, err := acquire()
	for client := ipc.New(socket); errors.Is(err, lock.ErrLocked); {
		pingErr := client.Ping(ctx)
		if pingErr == nil || errors.Is(pingErr, ipc.ErrVersion) {
			return nil, nil, ErrRunning
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(ipc.Poll):
			file, err = acquire()
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if conn, err := net.DialTimeout("unix", socket, ipc.Check); err == nil {
		_ = conn.Close()
		lock.Close(file)
		return nil, nil, ErrRunning
	}

	_ = os.Remove(socket)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		lock.Close(file)
		return nil, nil, err
	}
	if err := errors.Join(os.Chmod(socket, 0o600), ipc.Chown(socket, nil), ipc.Chown(file.Name(), file)); err != nil {
		_ = listener.Close()
		lock.Close(file)
		return nil, nil, err
	}
	return listener, func() { lock.Close(file) }, nil
}

func (s *Server) Done() <-chan struct{} { return s.ctx.Done() }

func (s *Server) Serve(listener *net.UnixListener) error {
	var handlers sync.WaitGroup
	handlers.Go(s.autoRefresh)
	handlers.Go(func() {
		<-s.ctx.Done()
		_ = listener.SetDeadline(time.Now()) // keep the socket open during elevation
	})
	for s.ctx.Err() == nil {
		conn, err := listener.Accept()
		if err != nil {
			s.cancel(err)
			break
		}
		select {
		case s.slots <- struct{}{}:
			handlers.Go(func() { s.handle(conn) })
		case <-s.ctx.Done():
			_ = conn.Close()
		}
	}
	handlers.Wait()
	if err := listener.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if cause := context.Cause(s.ctx); cause != context.Canceled {
		return cause
	}
	return nil
}
