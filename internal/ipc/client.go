package ipc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/version"
)

type Client struct {
	socket       string
	QuickTimeout time.Duration // dial, Ping and Snapshot
}

func New(socket string) *Client { return &Client{socket: socket, QuickTimeout: 500 * time.Millisecond} }

var ErrNoDaemon = errors.New("daemon is not running")

func (c *Client) open(ctx context.Context, req Request) (net.Conn, func(), error) {
	dialer := net.Dialer{Timeout: c.QuickTimeout}
	conn, err := dialer.DialContext(ctx, "unix", c.socket)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return nil, nil, err
	case errors.Is(err, os.ErrPermission):
		return nil, nil, errors.New("cannot access daemon: permission denied")
	case err != nil:
		return nil, nil, ErrNoDaemon
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	cleanup := func() {
		stop()
		_ = conn.Close()
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("%s write: %w", req.Method, transportError(ctx, err))
	}
	return conn, cleanup, nil
}

func receive[T any](decoder *json.Decoder) (T, error) {
	var out T
	var resp struct {
		Version string
		Success bool
		Result  json.RawMessage
		Error   json.RawMessage
	}
	if err := decoder.Decode(&resp); err != nil {
		return out, err
	}
	if resp.Version != version.Version {
		return out, fmt.Errorf("%w (client %s, daemon %s)", ErrVersion, version.Version, cmp.Or(resp.Version, "unversioned"))
	}
	if !resp.Success {
		var failure *Error
		if len(resp.Error) > 0 {
			if err := json.Unmarshal(resp.Error, &failure); err != nil {
				return out, err
			}
		}
		if failure == nil {
			return out, errors.New("daemon returned an empty error")
		}
		return out, failure
	}
	if resp.Result != nil {
		return out, json.Unmarshal(resp.Result, &out)
	}
	return out, nil
}

func call[T any](ctx context.Context, c *Client, method string, args Arguments) (T, error) {
	var out T
	timeout := Timeout
	if method == "Ping" || method == "Snapshot" {
		timeout = c.QuickTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, cleanup, err := c.open(ctx, Request{Version: version.Version, Method: method, Arguments: args})
	if err != nil {
		return out, err
	}
	defer cleanup()
	out, err = receive[T](json.NewDecoder(conn))
	return out, transportError(ctx, err)
}

func transportError(ctx context.Context, err error) error {
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
		return cmp.Or(ctx.Err(), err)
	}
	return err
}

func (c *Client) Ping(ctx context.Context) error { return c.command(ctx, "Ping", Arguments{}) }

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	return call[Snapshot](ctx, c, "Snapshot", Arguments{})
}

func (c *Client) AwaitConnection(ctx context.Context, ref domain.NodeRef, want *bool) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	pending := false
	for {
		snapshot, err := c.Snapshot(ctx)
		status := snapshot.Status
		switch {
		case errors.Is(err, ErrVersion):
			return snapshot, err
		case err != nil:
			pending = pending || errors.Is(err, ErrNoDaemon)
		case status.Error != "":
			return snapshot, errors.New(status.Error)
		case status.Connected && status.NodeRef == ref && (want == nil || status.Tun == *want):
			return snapshot, nil
		case pending:
			return snapshot, errors.New("daemon restarted without requested connection")
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if err != nil && !errors.Is(err, context.DeadlineExceeded) {
					return Snapshot{}, fmt.Errorf("waiting for connection: %w (%v)", ctx.Err(), err)
				}
				return Snapshot{}, fmt.Errorf("waiting for connection: %w", ctx.Err())
			}
			return Snapshot{}, ctx.Err()
		case <-time.After(Retry):
		}
	}
}
func (c *Client) AddSubscription(ctx context.Context, url string) (Subscription, error) {
	return call[Subscription](ctx, c, "AddSubscription", Arguments{URL: url})
}
func (c *Client) RemoveSubscription(ctx context.Context, id string) error {
	return c.command(ctx, "RemoveSubscription", Arguments{SubscriptionID: id})
}
func (c *Client) RemoveNode(ctx context.Context, ref domain.NodeRef) error {
	return c.command(ctx, "RemoveNode", Arguments{NodeID: ref.NodeID, SubscriptionID: ref.SubscriptionID})
}
func (c *Client) MoveSubscription(ctx context.Context, id string, dir int) error {
	return c.command(ctx, "MoveSubscription", Arguments{SubscriptionID: id, Direction: dir})
}
func (c *Client) RefreshSubscriptions(ctx context.Context, id string) error {
	return c.command(ctx, "RefreshSubscriptions", Arguments{SubscriptionID: id})
}
func (c *Client) Connect(ctx context.Context, ref domain.NodeRef, mode *bool) error {
	return c.command(ctx, "Connect", Arguments{NodeID: ref.NodeID, SubscriptionID: ref.SubscriptionID, Tun: mode})
}
func (c *Client) Disconnect(ctx context.Context) error {
	return c.command(ctx, "Disconnect", Arguments{})
}

func (c *Client) Probe(ctx context.Context, sub, id string) error {
	return c.command(ctx, "Probe", Arguments{SubscriptionID: sub, NodeID: id})
}

func (c *Client) SetTun(ctx context.Context, enable bool) error {
	return c.command(ctx, "SetTun", Arguments{Tun: new(enable)})
}

func (c *Client) SetSettings(ctx context.Context, previous, next domain.Settings) error {
	return c.command(ctx, "SetSettings", Arguments{Settings: next, PreviousSettings: previous})
}

func (c *Client) SetCollapsed(ctx context.Context, id string, collapsed *bool) error {
	return c.command(ctx, "SetCollapsed", Arguments{SubscriptionID: id, Collapsed: collapsed})
}

func (c *Client) Shutdown(ctx context.Context) error { return c.command(ctx, "Shutdown", Arguments{}) }

func (c *Client) command(ctx context.Context, method string, args Arguments) error {
	_, err := call[any](ctx, c, method, args)
	return err
}

func (c *Client) Watch(ctx context.Context, onUpdate func(Snapshot)) error {
	conn, cleanup, err := c.open(ctx, Request{Version: version.Version, Method: "Watch"})
	if err != nil {
		return err
	}
	defer cleanup()
	dec := json.NewDecoder(conn)
	for {
		snapshot, err := receive[Snapshot](dec)
		if err != nil {
			return fmt.Errorf("watch: %w", transportError(ctx, err))
		}
		onUpdate(snapshot)
	}
}
