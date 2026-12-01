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
	cancel     context.CancelFunc
	slots      chan struct{}
	watchSlots chan struct{}
	started    chan struct{}
	done       chan struct{}
	stop       chan struct{}
}

var ErrRunning = errors.New("another justrayd is already listening")

func New(ctx context.Context, app *core.Core) *Server {
	ctx, cancel := context.WithCancel(ctx)
	return &Server{
		core: app, ctx: ctx, cancel: cancel,
		slots: make(chan struct{}, 32), watchSlots: make(chan struct{}, 64),
		started: make(chan struct{}), done: make(chan struct{}), stop: make(chan struct{}, 1),
	}
}

func Listen(socket string) (net.Listener, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reservation, err := elevate.TakeReservation(socket + ".elevation.lock")
	if err != nil {
		return nil, nil, err
	}
	if reservation != nil {
		defer lock.Close(reservation)
	}
	var unlock func()
	for {
		if reservation == nil && elevate.Needed(syscall.EPERM) {
			var release func()
			release, err = lock.File(socket + ".elevation.lock")
			if err == nil {
				unlock, err = lock.File(socket + ".lock")
				release()
			}
		} else {
			unlock, err = lock.File(socket + ".lock")
		}
		if !errors.Is(err, lock.ErrLocked) {
			break
		}
		check, finish := context.WithTimeout(ctx, 100*time.Millisecond)
		pingErr := ipc.New(socket).Ping(check)
		finish()
		if pingErr == nil || errors.Is(pingErr, ipc.ErrVersion) {
			return nil, nil, ErrRunning
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(ipc.Retry):
		}
	}

	if err != nil {
		return nil, nil, err
	}

	if conn, err := net.DialTimeout("unix", socket, time.Second); err == nil {
		_ = conn.Close()
		unlock()
		return nil, nil, ErrRunning
	}

	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		unlock()
		return nil, nil, err
	}
	if err := ipc.Chown(socket, nil); err != nil {
		_ = listener.Close()
		unlock()
		return nil, nil, err
	}
	return listener, unlock, nil
}

func (s *Server) Serve(listener net.Listener) error {
	close(s.started)
	var handlers sync.WaitGroup
	stop := context.AfterFunc(s.ctx, func() { _ = listener.Close() })
	defer func() {
		s.cancel()
		_ = listener.Close()
		stop()
		handlers.Wait()
		close(s.done)
	}()

	for {
		if s.ctx.Err() != nil {
			return nil
		}
		conn, err := listener.Accept()
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case s.slots <- struct{}{}:
		case <-s.ctx.Done():
			_ = conn.Close()
			return nil
		}

		handlers.Go(func() { s.handle(conn) })
	}
}

func (s *Server) Shutdown() {
	s.cancel()
	select {
	case <-s.started:
		<-s.done
	default:
	}
}

func (s *Server) ShutdownRequested() <-chan struct{} { return s.stop }
