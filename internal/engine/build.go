package engine

import (
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
)

const tagMixed, tagTun, tagDirect, tagProxy = "mixed-in", "tun-in", "direct", "proxy"

var dnsStrategy = map[string]option.DomainStrategy{
	"ipv4":  option.DomainStrategy(C.DomainStrategyIPv4Only),
	"ipv6":  option.DomainStrategy(C.DomainStrategyPreferIPv6),
	"mixed": option.DomainStrategy(C.DomainStrategyPreferIPv4),
}

func build(config outbound.Config, s domain.Settings, logPath string, tun bool) option.Options {
	options := base(s, detour(s))
	options.Log = &option.LogOptions{Level: s.LogLevel, Output: logPath, Timestamp: true}
	options.Inbounds = []option.Inbound{{Type: C.TypeMixed, Tag: tagMixed, Options: &option.HTTPMixedInboundOptions{
		Listen:     new(badoption.Addr(listenAddr(s))),
		ListenPort: uint16(s.Port),
	}}}
	options.Outbounds = append(options.Outbounds, option.Outbound{Type: "justray-node", Tag: tagProxy, Options: &config})
	options.DNS.ReverseMapping = true
	options.Route.Final = final(s)
	options.Route.Rules = rules(s)
	detour := final(s)
	if detour == tagDirect {
		detour = ""
	}
	seen := make(map[string]bool)
	for _, list := range [][]string{s.Block, s.Direct, s.Proxy} {
		for _, rule := range list {
			kind, name, ok := strings.Cut(rule, ":")
			if !ok || kind != "geoip" && kind != "geosite" || seen[rule] {
				continue
			}
			seen[rule] = true
			tag := kind + "-" + name
			options.Route.RuleSet = append(options.Route.RuleSet, option.RuleSet{
				Type: C.RuleSetTypeRemote, Tag: []string{tag}, Format: C.RuleSetFormatBinary,
				RemoteOptions: option.RemoteRuleSet{
					URL:        "https://raw.githubusercontent.com/SagerNet/sing-" + kind + "/rule-set/" + tag + ".srs",
					HTTPClient: &option.HTTPClientOptions{Detour: detour},
				},
			})
		}
	}
	if len(options.Route.RuleSet) > 0 && logPath != "" {
		options.Experimental = &option.ExperimentalOptions{CacheFile: &option.CacheFileOptions{
			Enabled: true, Path: filepath.Join(filepath.Dir(filepath.Dir(logPath)), "cache.db"),
		}}
	}
	if tun {
		options.Inbounds = append(options.Inbounds, tunInbound(s))
	}
	return options
}

func base(s domain.Settings, detour string) option.Options {
	strategy := dnsStrategy[s.IPVersion]
	servers := dnsServers(s.DNS, detour, "remote")
	resolver := "remote"
	if detour != "" {
		resolver = "node"
		servers = append(servers, dnsServers(s.DNS, "", resolver)...)
	}
	return option.Options{
		Log: &option.LogOptions{Disabled: true},
		Route: &option.RouteOptions{
			AutoDetectInterface:   true,
			DefaultDomainResolver: &option.DomainResolveOptions{Server: resolver, Strategy: strategy},
		},
		Outbounds: []option.Outbound{{Type: C.TypeDirect, Tag: tagDirect, Options: &option.DirectOutboundOptions{}}},
		DNS:       &option.DNSOptions{Strategy: strategy, Servers: servers, Final: "remote"},
	}
}

func detour(s domain.Settings) string {
	if final(s) != tagProxy {
		return ""
	}
	host := s.DNS
	if u, err := url.Parse(s.DNS); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	} else if ap, err := netip.ParseAddrPort(s.DNS); err == nil {
		host = ap.Addr().String()
	}
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return ""
	}
	if addr, err := netip.ParseAddr(host); err == nil && (addr.IsLoopback() || addr.IsLinkLocalUnicast() || (s.BypassLocal == "on" && addr.IsPrivate())) {
		return ""
	}
	return tagProxy
}

func dnsServers(address, detourTag, tag string) []option.DNSServerOptions {
	remote := option.RemoteDNSServerOptions{Detour: detourTag, Server: address}
	transportType := C.DNSTypeUDP
	if detourTag != "" {
		transportType = C.DNSTypeTCP
	}
	u, _ := url.Parse(address) // Settings.Normalize validates the URL
	if u != nil && u.Hostname() != "" {
		transportType = C.DNSTypeHTTPS
		remote.Server = u.Hostname()
		if u.Port() != "" {
			port, _ := strconv.ParseUint(u.Port(), 10, 16)
			remote.ServerPort = uint16(port)
		}
	} else if endpoint, err := netip.ParseAddrPort(address); err == nil {
		remote.Server = endpoint.Addr().String()
		remote.ServerPort = endpoint.Port()
	}
	if transportType != C.DNSTypeHTTPS {
		return []option.DNSServerOptions{{Type: transportType, Tag: tag, Options: &remote}}
	}
	if _, err := netip.ParseAddr(remote.Server); err != nil {
		remote.DomainResolver = &option.DomainResolveOptions{Server: tag + "-bootstrap", Strategy: option.DomainStrategy(C.DomainStrategyPreferIPv4)}
	}
	servers := []option.DNSServerOptions{
		{
			Type: C.DNSTypeHTTPS,
			Tag:  tag,
			Options: &option.RemoteHTTPSDNSServerOptions{
				RemoteDNSServerOptions: remote,
				Path:                   u.EscapedPath(),
			},
		},
	}
	if remote.DomainResolver != nil {
		servers = append(servers, option.DNSServerOptions{Type: C.DNSTypeLocal, Tag: tag + "-bootstrap", Options: &option.LocalDNSServerOptions{}})
	}
	return servers
}

func listenAddr(s domain.Settings) netip.Addr {
	if s.AllowLAN == "on" {
		return netip.IPv4Unspecified()
	}
	return netip.MustParseAddr("127.0.0.1")
}
