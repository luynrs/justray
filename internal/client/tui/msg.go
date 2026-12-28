package tui

import (
	"context"
	"errors"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luynrs/justray/internal/ipc"
)

type completed struct {
	clearsConnecting bool
	err              error
}

type started struct{ err error }

type settingsSaved struct{ err error }

type imported struct{ err error }

type pushed struct {
	snapshot ipc.Snapshot
	err      error
}

func action(clearsConnecting bool, start, fn func() error) tea.Cmd {
	return func() tea.Msg {
		return completed{clearsConnecting: clearsConnecting, err: request(start, fn)}
	}
}

func request(start, fn func() error) error {
	if err := fn(); start == nil || !errors.Is(err, ipc.ErrNoDaemon) && !errors.Is(err, ipc.ErrVersion) {
		return err
	}
	if err := start(); err != nil {
		return err
	}
	return fn()
}

type tick struct{}

func watchCmd(ctx context.Context, c *ipc.Client, ch chan pushed) tea.Cmd {
	return tea.Batch(nextPush(ctx, ch), func() tea.Msg {
		retry := ipc.Poll
		for {
			err := c.Watch(ctx, func(snapshot ipc.Snapshot) {
				retry = ipc.Poll
				select {
				case ch <- pushed{snapshot: snapshot}:
				case <-ctx.Done():
				}
			})
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, ipc.ErrNoDaemon) || errors.Is(err, io.EOF) {
				err = ipc.ErrNoDaemon
			} else {
				retry = time.Second
			}
			select {
			case ch <- pushed{err: err}:
			case <-ctx.Done():
				return nil
			}
			select {
			case <-time.After(retry):
				retry = min(2*retry, time.Second)
			case <-ctx.Done():
				return nil
			}
		}
	})
}

func nextPush(ctx context.Context, ch <-chan pushed) tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-ch:
			return msg
		case <-ctx.Done():
			return nil
		}
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tick{} })
}
