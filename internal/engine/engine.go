package engine

import (
	"context"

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
	routing := prev.Routing
	routing.TunStrict = next.TunStrict // only matters for tun
	return !routing.Equal(next.Routing) || prev.LogLevel != next.LogLevel || prev.Port != next.Port || prev.AllowLAN != next.AllowLAN ||
		prev.IPVersion != next.IPVersion || prev.DNS != next.DNS ||
		tun && (prev.TunStack != next.TunStack || prev.TunMTU != next.TunMTU ||
			prev.DNSHijack != next.DNSHijack || prev.TunStrict != next.TunStrict)
}

type Result struct {
	Alive    bool
	Duration int
	Failure  string
	Error    string
}
