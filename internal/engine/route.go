package engine

import (
	"net/netip"
	"runtime"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"

	"github.com/luynrs/justray/internal/domain"
)

var (
	reject = option.RuleAction{
		Action:        C.RuleActionTypeReject,
		RejectOptions: option.RejectActionOptions{Method: C.RuleActionRejectMethodDefault},
	}
	toDirect = option.RuleAction{Action: C.RuleActionTypeRoute, RouteOptions: option.RouteActionOptions{Outbound: tagDirect}}
	toProxy  = option.RuleAction{Action: C.RuleActionTypeRoute, RouteOptions: option.RouteActionOptions{Outbound: tagProxy}}
)

func rules(s domain.Settings) []option.Rule {
	var out []option.Rule
	add := func(rule option.RawDefaultRule, action option.RuleAction) {
		out = append(out, option.Rule{Type: C.RuleTypeDefault, DefaultOptions: option.DefaultRule{
			RawDefaultRule: rule,
			RuleAction:     action,
		}})
	}
	if s.DNSHijack == "on" {
		add(option.RawDefaultRule{Inbound: []string{tagTun}, Port: []uint16{53}},
			option.RuleAction{Action: C.RuleActionTypeHijackDNS})
	}
	add(option.RawDefaultRule{Inbound: []string{tagTun}}, option.RuleAction{Action: C.RuleActionTypeSniff})
	if s.BlockQUIC == "on" {
		add(option.RawDefaultRule{Network: []string{"udp"}, Port: []uint16{443}}, reject)
	}

	match := func(list []string, action option.RuleAction) {
		groups := domain.SplitRules(list)
		if len(groups.ProcessNames) > 0 {
			add(option.RawDefaultRule{ProcessName: groups.ProcessNames}, action)
		}
		if len(groups.ProcessPaths) > 0 {
			add(option.RawDefaultRule{ProcessPath: groups.ProcessPaths}, action)
		}
		if len(groups.CIDRs) > 0 {
			add(option.RawDefaultRule{IPCIDR: groups.CIDRs}, action)
		}
		if len(groups.SourceCIDRs) > 0 {
			add(option.RawDefaultRule{SourceIPCIDR: groups.SourceCIDRs}, action)
		}
		if len(groups.Domains) > 0 {
			add(option.RawDefaultRule{DomainSuffix: groups.Domains}, action)
		}
		if len(groups.Keywords) > 0 {
			add(option.RawDefaultRule{DomainKeyword: groups.Keywords}, action)
		}
		if len(groups.Sets) > 0 {
			add(option.RawDefaultRule{RuleSet: groups.Sets}, action)
		}
	}

	match(s.Block, reject)
	match(s.Direct, toDirect)
	match(s.Proxy, toProxy)
	if s.BypassLocal == "on" {
		add(option.RawDefaultRule{IPIsPrivate: true}, toDirect)
	}
	return out
}

func tunInbound(s domain.Settings) option.Inbound {
	interfaceName := domain.Interface
	if runtime.GOOS == "darwin" {
		interfaceName = "" // macOS assigns utun names
	}

	tunOpts := &option.TunInboundOptions{
		InterfaceName: interfaceName,
		MTU:           uint32(s.TunMTU),
		Stack:         s.TunStack,
		Address:       []netip.Prefix{netip.MustParsePrefix("172.19.0.1/30")},
		AutoRoute:     true,
		StrictRoute:   s.TunStrict == "on",
	}
	if s.IPVersion != "ipv4" {
		tunOpts.Address = append(tunOpts.Address, netip.MustParsePrefix("fdfe:dcba:9876::1/126"))
	}
	return option.Inbound{Type: C.TypeTun, Tag: tagTun, Options: tunOpts}
}

func final(s domain.Settings) string {
	if s.Mode == "direct all" {
		return tagDirect
	}
	return tagProxy
}
