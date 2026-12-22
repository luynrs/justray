package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/domain"
)

func (c *Core) SetSettings(ctx context.Context, prev, next domain.Settings) error {
	return c.serialize(ctx, func(ctx context.Context) error {
		next, err := next.Normalize()
		if err != nil {
			return err
		}
		state := c.current()
		if autostart, autostartErr := c.readAutostart(ctx, nil); autostartErr == nil {
			state.Settings.Autostart = autostart
		} else if next.Autostart != "" && next.Autostart != state.Settings.Autostart {
			return autostartErr
		}
		if next.Autostart == "" {
			next.Autostart = state.Settings.Autostart
		}
		if !prev.Equal(state.Settings) {
			c.stMu.Lock()
			c.state.Settings.Autostart = state.Settings.Autostart
			c.stMu.Unlock()
			return errors.New("settings conflict")
		}
		if prev.Equal(next) {
			return nil
		}
		status := c.conn.Status()
		display := prev
		display.Emoji, display.ForceTTY, display.Details = next.Emoji, next.ForceTTY, next.Details
		reconfigure := !display.Equal(next)
		apply := reconfigure && status.Connected
		var node domain.Node
		if apply {
			node, _, err = find(state.Subscriptions, status.NodeRef)
			if err != nil {
				return err
			}
		}
		if reconfigure {
			if err := c.drainProbes(ctx); err != nil {
				return err
			}
		}
		if apply {
			err = c.external(func() error { return c.conn.Apply(ctx, node, status.NodeRef, next, status.Tun) })
		}
		if err == nil {
			if prev.Autostart != next.Autostart {
				_, err = c.readAutostart(ctx, new(next.Autostart == "on"))
			}
			if err == nil {
				err = ctx.Err()
			}
			if err == nil {
				err = c.store.SaveConfig(next)
			}
			if err != nil && prev.Autostart != next.Autostart {
				if _, rollbackErr := c.readAutostart(context.WithoutCancel(ctx), new(prev.Autostart == "on")); rollbackErr != nil {
					log.Error("cannot restore autostart: ", rollbackErr)
					err = fmt.Errorf("%w; cannot restore autostart: %w", err, rollbackErr)
					var readErr error
					state.Settings.Autostart, readErr = c.readAutostart(context.WithoutCancel(ctx), nil)
					if readErr != nil {
						log.Error("cannot read autostart status: ", readErr)
						err = fmt.Errorf("%w; cannot read autostart status: %w", err, readErr)
					}
				}
			}
		}
		if err != nil {
			if apply {
				if rollbackErr := c.external(func() error {
					return c.conn.Apply(context.WithoutCancel(ctx), node, status.NodeRef, state.Settings, status.Tun)
				}); rollbackErr != nil {
					log.Error("cannot restore settings: ", rollbackErr)
					err = fmt.Errorf("%w; cannot restore settings: %w", err, rollbackErr)
				}
			}
			next = state.Settings
		}
		c.stMu.Lock()
		c.state.Settings = next
		c.stMu.Unlock()
		return err
	})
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
