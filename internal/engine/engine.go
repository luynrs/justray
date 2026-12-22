package engine

import (
	"context"
	"slices"

	"github.com/luynrs/justray/internal/domain"
)

type Engine interface {
	Apply(context.Context, Spec) error
	Probe(context.Context, []domain.Node, domain.Settings, func(int, Result)) error
	Stop() error
	Running() bool
}

type Spec struct {
	Node     domain.Node
	Settings domain.Settings
	Tun      bool
}

func (s Spec) systemProxy() bool { return !s.Tun && s.Settings.ProxyType == "system" }

func rebuilds(prev, next domain.Settings, tun bool) bool {
	return prev.LogLevel != next.LogLevel || prev.Port != next.Port || prev.AllowLAN != next.AllowLAN ||
		prev.IPVersion != next.IPVersion || prev.DNS != next.DNS ||
		prev.Mode != next.Mode || prev.BypassLocal != next.BypassLocal ||
		prev.BlockQUIC != next.BlockQUIC || !slices.Equal(prev.Direct, next.Direct) ||
		!slices.Equal(prev.Proxy, next.Proxy) || !slices.Equal(prev.Block, next.Block) ||
		tun && (prev.TunStack != next.TunStack || prev.TunMTU != next.TunMTU ||
			prev.DNSHijack != next.DNSHijack || prev.TunStrict != next.TunStrict)
}

type Result struct {
	Alive    bool
	Duration int
	Failure  string
	Error    string
}
