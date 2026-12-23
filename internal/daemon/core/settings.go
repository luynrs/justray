package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/platform/autostart"
)

func (c *Core) SetSettings(ctx context.Context, prev, next domain.Settings) error {
	return c.serialize(ctx, func(ctx context.Context) error {
		next, err := next.Normalize()
		if err != nil {
			return err
		}

		state := c.current()
		if value, err := c.autostart(ctx, ""); err == nil {
			state.Settings.Autostart = value
		} else if next.Autostart != "" && next.Autostart != state.Settings.Autostart {
			return err
		}
		next.Autostart = cmp.Or(next.Autostart, state.Settings.Autostart)
		switch {
		case !prev.Equal(state.Settings):
			err = errors.New("settings conflict")
		case prev.Equal(next):
			return nil
		default:
			state.Settings, err = c.applySettings(ctx, state, next)
		}
		c.stMu.Lock()
		c.state.Settings = state.Settings
		c.stMu.Unlock()
		return err
	})
}

func (c *Core) applySettings(ctx context.Context, state store.State, next domain.Settings) (domain.Settings, error) {
	prev := state.Settings
	display := prev
	display.Emoji, display.ForceTTY, display.Details = next.Emoji, next.ForceTTY, next.Details
	if display.Equal(next) {
		return c.saveSettings(ctx, prev, next)
	}

	status := c.conn.Status()
	var node domain.Node
	var err error
	if status.Connected {
		if node, _, err = find(state.Subscriptions, status.NodeRef); err != nil {
			return prev, err
		}
	}
	if err := c.drainProbes(ctx); err != nil {
		return prev, err
	}
	if !status.Connected {
		return c.saveSettings(ctx, prev, next)
	}

	apply := func(ctx context.Context, settings domain.Settings) error {
		return c.external(func() error { return c.conn.Apply(ctx, node, status.NodeRef, settings, status.Tun) })
	}
	if err = apply(ctx, next); err == nil {
		state.Settings, err = c.saveSettings(ctx, prev, next)
	}
	if err != nil {
		err = rollbackError(err, "restore settings", apply(context.WithoutCancel(ctx), state.Settings))
	}
	return state.Settings, err
}

func (c *Core) saveSettings(ctx context.Context, prev, next domain.Settings) (domain.Settings, error) {
	changed := prev.Autostart != next.Autostart
	var err error
	if changed {
		_, err = c.autostart(ctx, next.Autostart)
	}
	if err = cmp.Or(err, ctx.Err()); err == nil {
		err = c.store.SaveConfig(next)
	}
	if err == nil {
		return next, nil
	}

	if changed {
		ctx = context.WithoutCancel(ctx)
		if _, restoreErr := c.autostart(ctx, prev.Autostart); restoreErr != nil {
			err = rollbackError(err, "restore autostart", restoreErr)
			var readErr error
			prev.Autostart, readErr = c.autostart(ctx, "")
			err = rollbackError(err, "read autostart status", readErr)
		}
	}
	return prev, err
}

func (c *Core) autostart(ctx context.Context, value string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := c.external(func() error {
		if value != "" {
			return autostart.Set(ctx, value == "on")
		}
		var err error
		value, err = autostart.Current(ctx)
		return err
	})
	return value, err
}

func (c *Core) SetCollapsed(ctx context.Context, id string, collapsed *bool) error {
	if err := c.lockChange(ctx, true); err != nil {
		return err
	}
	defer c.opMu.Unlock()
	next := c.current()
	if _, err := subIndex(next.Subscriptions, id); err != nil {
		return err
	}
	i := slices.Index(next.Collapsed, id)
	if collapsed != nil && (i >= 0) == *collapsed {
		return nil
	}
	if i < 0 {
		next.Collapsed = append(next.Collapsed, id)
	} else {
		next.Collapsed = slices.Delete(next.Collapsed, i, i+1)
	}
	return c.commit(next)
}
