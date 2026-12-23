package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/version"
)

func (s *Server) handle(conn net.Conn) {
	slots := s.slots
	stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	defer func() {
		stop()
		_ = conn.Close()
		<-slots
	}()
	_ = conn.SetReadDeadline(time.Now().Add(ipc.Timeout))

	var req ipc.Request
	if err := json.NewDecoder(io.LimitReader(conn, 32<<20)).Decode(&req); err != nil { // max req size
		if !errors.Is(err, io.EOF) {
			_ = reply(conn, nil, fmt.Errorf("invalid request: %w", err))
		}
		return
	}
	switch req.Method {
	case "Ping":
		_ = reply(conn, "pong", nil)
		return
	case "Shutdown":
		_ = reply(conn, nil, nil)
		select {
		case s.stop <- struct{}{}:
		default:
		}
		return
	}
	if req.Version != version.Version {
		_ = reply(conn, nil, ipc.ErrVersion)
		return
	}
	if req.Method == "Snapshot" {
		_ = reply(conn, s.core.Snapshot(), nil)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if req.Method == "Watch" {
		select {
		case s.watchSlots <- struct{}{}:
			<-slots
			slots = s.watchSlots
			s.watch(conn)
		default:
			_ = reply(conn, nil, errors.New("too many watchers"))
		}
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, ipc.Timeout)
	defer cancel()
	go drain(conn, cancel)
	result, err := s.dispatch(ctx, req)
	_ = reply(conn, result, err)
	s.core.RequestRestart(err)
}

func (s *Server) dispatch(ctx context.Context, req ipc.Request) (any, error) {
	a := req.Arguments
	switch req.Method {
	case "AddSubscription":
		return s.core.AddSubscription(ctx, a.URL)
	case "RemoveSubscription":
		return nil, s.core.RemoveSubscription(ctx, a.SubscriptionID)
	case "RemoveNode":
		return nil, s.core.RemoveNode(ctx, domain.NodeRef{SubscriptionID: a.SubscriptionID, NodeID: a.NodeID})
	case "MoveSubscription":
		return nil, s.core.MoveSubscription(ctx, a.SubscriptionID, a.Direction)
	case "RefreshSubscriptions":
		if a.SubscriptionID == "" {
			return nil, s.core.RefreshSubscriptions(ctx)
		}
		return nil, s.core.RefreshSubscriptions(ctx, a.SubscriptionID)
	case "Probe":
		return nil, s.core.Probe(ctx, a.SubscriptionID, a.NodeID)
	case "Connect":
		return nil, s.core.Connect(ctx, a.NodeID, a.SubscriptionID, a.Tun)
	case "Disconnect":
		return nil, s.core.Disconnect(ctx)
	case "SetTun":
		if a.Tun == nil {
			return nil, errors.New("missing TUN mode")
		}
		return nil, s.core.SetTun(ctx, *a.Tun)
	case "SetSettings":
		return nil, s.core.SetSettings(ctx, a.PreviousSettings, a.Settings)
	case "SetCollapsed":
		return nil, s.core.SetCollapsed(ctx, a.SubscriptionID, a.Collapsed)
	}
	return nil, fmt.Errorf("unknown method: %s", req.Method)
}

func drain(conn net.Conn, cancel context.CancelFunc) {
	_, _ = io.Copy(io.Discard, conn)
	cancel()
}

func (s *Server) watch(conn net.Conn) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	go drain(conn, cancel)
	snapshot, updates, cancelWatch := s.core.Watch()
	defer cancelWatch()
	for reply(conn, snapshot, nil) == nil {
		select {
		case <-ctx.Done():
			return
		case snapshot = <-updates:
		}
	}
}

func reply(conn net.Conn, result any, err error) error {
	resp := ipc.Response{Version: version.Version, Success: true}
	if err == nil {
		resp.Result, err = json.Marshal(result)
	}
	if err != nil {
		resp.Success = false
		resp.Error = &ipc.Error{Type: ipc.ErrorType(err), Message: err.Error()}
	}
	if err := conn.SetWriteDeadline(time.Now().Add(ipc.Timeout)); err != nil {
		return err
	}
	return json.NewEncoder(conn).Encode(resp)
}
