package core

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/platform/autostart"
)

func (c *Core) SetSettings(ctx context.Context, ifMatch string, next domain.Settings) error {
	next, err := next.Normalize()
	if err != nil {
		return err
	}
	return c.change(ctx, func(ctx context.Context) error {
		if status, err := systemAutostart(ctx, ""); err == nil {
			c.setAutostartStatus(status)
		} else if next.Autostart != "" && next.Autostart != c.state.Settings.Autostart {
			return err
		}
		prev := c.state.Settings
		if hash, err := prev.Hash(); err != nil {
			return err
		} else if hash != ifMatch {
			return errors.New("settings conflict")
		}
		next.Autostart = cmp.Or(next.Autostart, prev.Autostart)
		if prev.Equal(next) {
			return nil
		}

		networkChanged := prev.LogLevel != next.LogLevel ||
			prev.Connection != next.Connection || !prev.Routing.Equal(next.Routing)
		if networkChanged && c.conn.Status().Connected {
			state := c.state
			state.Settings = next
			return c.applyConnection(ctx, state, false, func(store.Session) error { return c.saveSettings(ctx, prev, next) })
		}
		if networkChanged || prev.ProbeURL != next.ProbeURL {
			c.cancelProbes()
		}
		return c.saveSettings(ctx, prev, next)
	})
}

func (c *Core) saveSettings(ctx context.Context, prev, next domain.Settings) error {
	autostartChanged := prev.Autostart != next.Autostart
	var err error
	if autostartChanged {
		_, err = systemAutostart(ctx, next.Autostart)
	}
	if err = cmp.Or(err, ctx.Err()); err == nil {
		config := prev
		config.Autostart = next.Autostart // ignore os-managed autostart when comparing configs
		if !config.Equal(next) {
			err = c.store.SaveConfig(next)
		}
	}
	if err == nil {
		c.stMu.Lock()
		c.state.Settings = next
		c.stMu.Unlock()
	} else if autostartChanged {
		ctx = context.WithoutCancel(ctx)
		if _, restoreErr := systemAutostart(ctx, prev.Autostart); restoreErr != nil {
			err = rollbackError(err, "restore autostart", restoreErr)
			status, readErr := systemAutostart(ctx, "")
			c.setAutostartStatus(status)
			err = rollbackError(err, "read autostart status", readErr)
		}
	}
	return err
}

func (c *Core) setAutostartStatus(status string) {
	c.stMu.Lock()
	c.state.Settings.Autostart = status
	c.stMu.Unlock()
}

// an empty value reads the current state without changing it
func systemAutostart(ctx context.Context, value string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if value == "" {
		return autostart.Current(ctx)
	}
	return value, autostart.Set(ctx, value == "on")
}
