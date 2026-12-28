package domain

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultPort      = 10808
	DefaultDNS       = "https://1.1.1.1/dns-query"
	DefaultLogLevel  = "error"
	DefaultTunMTU    = 9000
	DefaultTunStack  = "gvisor"
	DefaultIPVersion = "ipv4"
	DefaultRefresh   = 6
	DefaultProbeURL  = "http://www.gstatic.com/generate_204"
	Interface        = "justray"
)

var (
	LogLevels  = []string{"error", "warn", "info", "debug"}
	TunStacks  = []string{"gvisor", "system", "mixed"}
	IPVersions = []string{"ipv4", "ipv6", "mixed"}
	Modes      = []string{"proxy all", "direct all"}
	ProxyTypes = []string{"local", "system"}
	Toggle     = []string{"on", "off"}
)

type Settings struct {
	General    `json:"general"`
	Connection `json:"connection"`
	Routing    `json:"routing"`
}

type General struct {
	Autostart    string  `json:"autostart,omitempty"` // on/off, managed by the os
	RefreshEvery int     `json:"refresh_hours"`       // 0 = never
	Emoji        string  `json:"emoji"`
	ForceTTY     string  `json:"force_tty"` // on/off
	LogLevel     string  `json:"log_level"`
	ProbeURL     string  `json:"probe_url"`
	Details      Details `json:"details"`
}

type Details struct {
	Address   string `json:"address"`
	Transport string `json:"transport"`
	Protocol  string `json:"protocol"`
}

type Connection struct {
	ProxyType string `json:"proxy_type"`
	Port      int    `json:"port"`
	AllowLAN  string `json:"allow_lan"` // on/off
	IPVersion string `json:"ip_version"`
	TunStack  string `json:"stack"`
	TunMTU    int    `json:"mtu"`
	DNS       string `json:"dns"`
	DNSHijack string `json:"dns_hijack"` // on/off, empty = on
}

type Routing struct {
	Mode        string   `json:"mode"`         // proxy all/direct all, empty = proxy all
	BypassLocal string   `json:"bypass_local"` // on/off, empty = on
	TunStrict   string   `json:"strict_route"` // on/off, empty = on
	BlockQUIC   string   `json:"block_quic"`   // on/off, empty = off
	Direct      []string `json:"direct"`       // forced direct
	Proxy       []string `json:"proxy"`        // forced proxy
	Block       []string `json:"block"`        // reject
}

func (s Settings) Equal(o Settings) bool {
	return s.General == o.General && s.Connection == o.Connection && s.Routing.Equal(o.Routing)
}

func (r Routing) Equal(o Routing) bool {
	return r.Mode == o.Mode && r.BypassLocal == o.BypassLocal && r.TunStrict == o.TunStrict &&
		r.BlockQUIC == o.BlockQUIC &&
		slices.Equal(r.Direct, o.Direct) && slices.Equal(r.Proxy, o.Proxy) && slices.Equal(r.Block, o.Block)
}

func (s Settings) Hash() (string, error) {
	// nil and empty rule lists compare equal
	for _, rules := range []*[]string{&s.Direct, &s.Proxy, &s.Block} {
		if len(*rules) == 0 {
			*rules = nil
		}
	}
	h := sha256.New()
	err := json.NewEncoder(h).Encode(s)
	return fmt.Sprintf("%x", h.Sum(nil)), err
}

func (s Settings) Clone() Settings {
	s.Direct = slices.Clone(s.Direct)
	s.Proxy = slices.Clone(s.Proxy)
	s.Block = slices.Clone(s.Block)
	return s
}

// apply defaults and validate settings
func (s Settings) Normalize() (Settings, error) {
	s.ProxyType = strings.ToLower(s.ProxyType)
	checks := []error{
		num("port", &s.Port, DefaultPort, 1, 65535),
		num("mtu", &s.TunMTU, DefaultTunMTU, 1280, 65535),
		num("refresh interval", &s.RefreshEvery, 0, 0, 24*30),
		one("log level", &s.LogLevel, DefaultLogLevel, LogLevels),
		one("stack", &s.TunStack, DefaultTunStack, TunStacks),
		one("ip version", &s.IPVersion, DefaultIPVersion, IPVersions),
		one("proxy type", &s.ProxyType, "local", ProxyTypes),
		one("mode", &s.Mode, "proxy all", Modes),
		one("strict route", &s.TunStrict, "on", Toggle),
		one("dns hijack", &s.DNSHijack, "on", Toggle),
		one("allow lan", &s.AllowLAN, "off", Toggle),
		one("direct lan", &s.BypassLocal, "on", Toggle),
		one("block quic", &s.BlockQUIC, "off", Toggle),
		one("force tty", &s.ForceTTY, "off", Toggle),
		one("emoji", &s.Emoji, "off", Toggle),
		one("node address", &s.Details.Address, "on", Toggle),
		one("node transport", &s.Details.Transport, "off", Toggle),
		one("node protocol", &s.Details.Protocol, "on", Toggle),
		text("dns", &s.DNS, DefaultDNS, "IP address or HTTPS URL", isDNS),
		text("probe url", &s.ProbeURL, DefaultProbeURL, "HTTP(S) URL", isURL),
		canon(&s.Direct),
		canon(&s.Proxy),
		canon(&s.Block),
		CheckRuleConflicts(s.Direct, s.Proxy),
	}
	if s.Autostart != "" {
		checks = append(checks, one("autostart", &s.Autostart, "off", Toggle))
	}
	for _, err := range checks {
		if err != nil {
			return s, err
		}
	}
	return s, nil
}

func num(name string, v *int, def, lo, hi int) error {
	*v = cmp.Or(*v, def)
	if *v < lo || *v > hi {
		return fmt.Errorf("%s out of range (%d-%d): %d", name, lo, hi, *v)
	}
	return nil
}

func one(name string, v *string, def string, allowed []string) error {
	*v = cmp.Or(*v, def)
	if !slices.Contains(allowed, *v) {
		return fmt.Errorf("invalid %s (allowed: %s): %s", name, strings.Join(allowed, ", "), *v)
	}
	return nil
}

func text(name string, v *string, def, want string, ok func(string) bool) error {
	*v = cmp.Or(strings.TrimSpace(*v), def)
	if !ok(*v) {
		return fmt.Errorf("invalid %s: expected %s", name, want)
	}
	return nil
}

func canon(list *[]string) error {
	out := make([]string, 0, len(*list))
	seen := make(map[string]struct{}, len(*list))
	for _, raw := range *list {
		rule, err := ParseRule(raw)
		if err != nil {
			return err
		}
		if _, exists := seen[rule]; !exists {
			out = append(out, rule)
			seen[rule] = struct{}{}
		}
	}
	*list = out
	return nil
}

func CheckRuleConflicts(a, b []string) error {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	rules := make(map[string]struct{}, len(b))
	for _, rule := range b {
		rules[rule] = struct{}{}
	}
	for _, rule := range a {
		if _, exists := rules[rule]; exists {
			return fmt.Errorf("rule defined in both direct and proxy: %s", rule)
		}
	}
	return nil
}

func isAddr(v string) bool {
	_, err := netip.ParseAddr(v)
	return err == nil
}

func isURL(v string) bool {
	u, err := url.Parse(v)
	return err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func isDNS(v string) bool {
	if isAddr(v) {
		return true
	}
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Port() != 0
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Port() != "" {
		port, parseErr := strconv.ParseUint(u.Port(), 10, 16)
		return parseErr == nil && port != 0
	}
	return true
}

type routingRuleKind uint8

const (
	ruleInvalid routingRuleKind = iota
	ruleCIDR
	ruleSourceCIDR
	ruleDomain
	ruleKeyword
	ruleProcess
	rulePath
	ruleSet
)

func ParseRule(raw string) (string, error) {
	rule := strings.TrimSpace(raw)
	if rule == "" || !utf8.ValidString(rule) || strings.IndexFunc(rule, unicode.IsControl) >= 0 || strings.Contains(rule, "://") {
		return "", fmt.Errorf("invalid routing rule: %s", raw)
	}
	kind, rule := classify(rule)
	switch kind {
	case ruleInvalid:
		return "", fmt.Errorf("invalid routing rule: %s", raw)
	case ruleSourceCIDR:
		return "src:" + rule, nil
	case ruleSet:
		_, name, _ := strings.Cut(rule, ":")
		if name == "" {
			return "", fmt.Errorf("invalid routing rule: %s", raw)
		}
		for i, char := range name {
			if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || i > 0 && strings.ContainsRune("-_!@", char) {
				continue
			}
			return "", fmt.Errorf("invalid routing rule: %s", raw)
		}
	case rulePath:
		if separator := strings.IndexAny(rule, `/\`); separator > 0 && isAddr(rule[:separator]) {
			return "", fmt.Errorf("invalid routing rule: %s", raw)
		}
	case ruleDomain, ruleKeyword:
		wildcard := strings.HasPrefix(rule, "*")
		body := rule
		if strings.Contains(rule, "*") {
			body = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(rule, "*"), "*"), ".")
			if body == "" || strings.ContainsAny(body, "* :@?#") {
				return "", fmt.Errorf("invalid routing rule: %s", raw)
			}
		}
		if kind == ruleDomain {
			normalized, ok := normalize(body)
			if !ok {
				return "", fmt.Errorf("invalid routing rule: %s", raw)
			}
			if wildcard {
				return "*." + normalized, nil
			}
			return normalized, nil
		}
		return "*" + strings.ToLower(body) + "*", nil
	case ruleProcess:
		if strings.Contains(rule, ":") || strings.Trim(rule, ".") == "" {
			return "", fmt.Errorf("invalid routing rule: %s", raw)
		}
	}
	return rule, nil
}

type RuleGroups struct {
	CIDRs, SourceCIDRs         []string
	Domains, Keywords          []string
	ProcessNames, ProcessPaths []string
	Sets                       []string
}

func SplitRules(list []string) RuleGroups {
	var groups RuleGroups
	for _, rule := range list {
		kind, rule := classify(rule)
		switch kind {
		case ruleSourceCIDR:
			groups.SourceCIDRs = append(groups.SourceCIDRs, rule)
		case ruleCIDR:
			groups.CIDRs = append(groups.CIDRs, rule)
		case rulePath:
			groups.ProcessPaths = append(groups.ProcessPaths, rule)
		case ruleSet:
			groups.Sets = append(groups.Sets, strings.Replace(rule, ":", "-", 1))
		case ruleKeyword:
			groups.Keywords = append(groups.Keywords, strings.Trim(rule, "*."))
		case ruleDomain:
			groups.Domains = append(groups.Domains, strings.TrimPrefix(rule, "*"))
		case ruleProcess:
			groups.ProcessNames = append(groups.ProcessNames, rule)
		}
	}
	return groups
}

func classify(rule string) (routingRuleKind, string) {
	tag, value, found := strings.Cut(rule, ":")
	if found && (strings.EqualFold(tag, "geoip") || strings.EqualFold(tag, "geosite")) {
		return ruleSet, strings.ToLower(rule)
	}
	if found && strings.EqualFold(tag, "src") {
		parsed, ok := parsePrefix(value)
		if !ok {
			return ruleInvalid, ""
		}
		return ruleSourceCIDR, parsed.String()
	}
	if parsed, ok := parsePrefix(rule); ok {
		return ruleCIDR, parsed.String()
	}
	switch {
	case strings.ContainsAny(rule, `/\`):
		return rulePath, rule
	case strings.Contains(rule, "*"):
		if strings.HasSuffix(rule, "*") {
			return ruleKeyword, rule
		}
		return ruleDomain, rule
	case strings.HasPrefix(rule, "."), strings.Contains(rule, " "), len(rule) >= 4 && strings.EqualFold(rule[len(rule)-4:], ".exe"):
		return ruleProcess, rule
	case strings.Contains(rule, "."):
		return ruleDomain, rule
	}
	return ruleProcess, rule
}

func normalize(rule string) (string, bool) {
	host := strings.ToLower(strings.TrimSuffix(rule, "."))
	if host == "" || len(host) > 253 || isAddr(host) || strings.HasSuffix(host, ".exe") {
		return "", false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, char := range label {
			if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' || char == '_' {
				continue
			}
			return "", false
		}
	}
	return host, true
}

func parsePrefix(raw string) (netip.Prefix, bool) {
	if parsed, err := netip.ParsePrefix(raw); err == nil {
		return parsed.Masked(), true
	}
	address, err := netip.ParseAddr(raw)
	if err != nil || address.Zone() != "" {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(address, address.BitLen()), true
}
