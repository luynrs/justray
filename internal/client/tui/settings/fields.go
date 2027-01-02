package settings

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/luynrs/justray/internal/domain"
)

type tab struct {
	name   string
	fields []field
}

type field struct {
	name, hint string
	text       *string
	number     *int
	hours      bool
	enum       []string
	multi      []toggle
	rules      *[]string
	conflicts  *[]string
}

type toggle struct {
	name  string
	value *string
}

func tabs(s *domain.Settings) []tab {
	return []tab{
		{"General", []field{
			{name: "Autostart", text: &s.Autostart, enum: domain.Toggle, hint: "unknown"},
			{name: "Auto-refresh", number: &s.RefreshEvery, hours: true, hint: "Never"},
			{name: "Show emoji", text: &s.Emoji, enum: domain.Toggle},
			{name: "Force TTY", text: &s.ForceTTY, enum: domain.Toggle},
			{name: "Log level", text: &s.LogLevel, enum: domain.LogLevels},
			{name: "Node details", multi: []toggle{
				{"Address", &s.Details.Address},
				{"Transport", &s.Details.Transport},
				{"Protocol", &s.Details.Protocol},
			}},
			{name: "Probe URL", text: &s.ProbeURL, hint: domain.DefaultProbeURL},
		}},
		{"Connection", []field{
			{name: "Proxy type", text: &s.ProxyType, enum: domain.ProxyTypes},
			{name: "Proxy port", number: &s.Port, hint: strconv.Itoa(domain.DefaultPort)},
			{name: "Preferred IP type", text: &s.IPVersion, enum: domain.IPVersions},
			{name: "Allow LAN", text: &s.AllowLAN, enum: domain.Toggle},
			{name: "Tunnel stack", text: &s.TunStack, enum: domain.TunStacks},
			{name: "Tunnel MTU", number: &s.TunMTU, hint: strconv.Itoa(domain.DefaultTunMTU)},
			{name: "DNS hijack", text: &s.DNSHijack, enum: domain.Toggle},
			{name: "DNS server", text: &s.DNS, hint: domain.DefaultDNS},
		}},
		{"Routing", []field{
			{name: "Default route", text: &s.Default, enum: domain.Routes},
			{name: "Direct LAN", text: &s.DirectLAN, enum: domain.Toggle},
			{name: "Strict route", text: &s.TunStrict, enum: domain.Toggle},
			{name: "Block QUIC", text: &s.BlockQUIC, enum: domain.Toggle},
			{name: "Direct", rules: &s.Direct, conflicts: &s.Proxy},
			{name: "Proxy", rules: &s.Proxy, conflicts: &s.Direct},
			{name: "Block", rules: &s.Block},
		}},
	}
}

func (f *field) options() int { return max(len(f.enum), len(f.multi)) }

func (f *field) rows() int {
	if f.rules != nil {
		return len(*f.rules) + 1
	}
	return 1
}

func (r row) removable() bool { return r.rules != nil && r.index < len(*r.rules) }

func (r row) value() string {
	switch {
	case r.removable():
		return (*r.rules)[r.index]
	case r.rules != nil:
		return ""
	case r.hours:
		if *r.number == 0 {
			return ""
		}
		return strconv.Itoa(*r.number) + "h"
	case r.number != nil:
		return strconv.Itoa(*r.number)
	case len(r.multi) > 0:
		var selected []string
		for _, option := range r.multi {
			if *option.value == "on" {
				selected = append(selected, option.name)
			}
		}
		return cmp.Or(strings.Join(selected, ", "), "None")
	default:
		return *r.text
	}
}

func (r row) assign(in string) error {
	in = strings.TrimSpace(in)
	switch {
	case r.rules != nil:
		return r.setRule(in)
	case r.number != nil:
		if r.hours {
			in = cmp.Or(strings.TrimSpace(strings.TrimSuffix(in, "h")), "0")
		} else {
			in = cmp.Or(in, r.hint)
		}
		value, err := strconv.Atoi(in)
		if err != nil {
			return fmt.Errorf("not an integer: %s", in)
		}
		if r.hours && value < 0 {
			return fmt.Errorf("invalid refresh interval: %s", in)
		}
		*r.number = value
	default:
		*r.text = cmp.Or(in, r.hint)
	}
	return nil
}

func (r row) setRule(in string) error {
	rules := *r.rules
	if in == "" {
		if r.removable() {
			*r.rules = slices.Delete(rules, r.index, r.index+1)
		}
		return nil
	}
	rule, err := domain.ParseRule(in)
	if err != nil {
		return err
	}
	if i := slices.Index(rules, rule); i >= 0 {
		if r.removable() && i != r.index {
			return fmt.Errorf("rule already exists in %s: %s", strings.ToLower(r.name), rule)
		}
		return nil
	}
	if r.conflicts != nil {
		if err := domain.CheckRuleConflicts(*r.conflicts, []string{rule}); err != nil {
			return err
		}
	}
	if r.removable() {
		rules[r.index] = rule
	} else {
		*r.rules = append(*r.rules, rule)
	}
	return nil
}
