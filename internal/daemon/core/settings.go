package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/domain"
)

func (c *Core) SetSettings(ctx context.Context, expected, settings domain.Settings) error {
	return c.serialize(ctx, func(ctx context.Context) error {
		settings, err := settings.Normalize()
		if err != nil {
			return err
		}
		previous := c.current()
		if current, autostartErr := c.readAutostart(ctx, nil); autostartErr == nil {
			previous.Settings.Autostart = current
		} else if settings.Autostart != "" && settings.Autostart != previous.Settings.Autostart {
			return autostartErr
		}
		if settings.Autostart == "" {
			settings.Autostart = previous.Settings.Autostart
		}
		if !expected.Equal(previous.Settings) {
			c.stMu.Lock()
			c.state.Settings.Autostart = previous.Settings.Autostart
			c.stMu.Unlock()
			return errors.New("settings conflict")
		}
		if settings.Equal(previous.Settings) {
			return nil
		}
		status := c.conn.Status()
		display := previous.Settings
		display.Emoji, display.ForceTTY, display.Details = settings.Emoji, settings.ForceTTY, settings.Details
		reconfigure := !settings.Equal(display)
		apply := reconfigure && status.Connected
		var node domain.Node
		if apply {
			node, _, err = find(previous.Subscriptions, status.NodeRef)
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
			err = c.external(func() error { return c.conn.Apply(ctx, node, status.NodeRef, settings, status.Tun) })
		}
		if err == nil {
			if settings.Autostart != previous.Settings.Autostart {
				_, err = c.readAutostart(ctx, new(settings.Autostart == "on"))
			}
			if err == nil {
				err = ctx.Err()
			}
			if err == nil {
				err = c.store.SaveConfig(settings)
			}
			if err != nil && settings.Autostart != previous.Settings.Autostart {
				if _, rollbackErr := c.readAutostart(context.WithoutCancel(ctx), new(previous.Settings.Autostart == "on")); rollbackErr != nil {
					log.Error("cannot restore autostart: ", rollbackErr)
					err = fmt.Errorf("%w; cannot restore autostart: %w", err, rollbackErr)
					var readErr error
					previous.Settings.Autostart, readErr = c.readAutostart(context.WithoutCancel(ctx), nil)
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
					return c.conn.Apply(context.WithoutCancel(ctx), node, status.NodeRef, previous.Settings, status.Tun)
				}); rollbackErr != nil {
					log.Error("cannot restore settings: ", rollbackErr)
					err = fmt.Errorf("%w; cannot restore settings: %w", err, rollbackErr)
				}
			}
			settings = previous.Settings
		}
		c.stMu.Lock()
		c.state.Settings = settings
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
