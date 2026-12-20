package engine

import (
	"github.com/luynrs/justray/internal/domain"
	"testing"
)

func TestSourceRouting(t *testing.T) {
	for raw, want := range map[string]string{
		"SRC:192.168.230.2":     "src:192.168.230.2/32",
		"src:192.168.230.42/24": "src:192.168.230.0/24",
		"src:2001:db8::1":       "src:2001:db8::1/128",
		"192.168.230.2":         "192.168.230.2/32",
	} {
		got, err := domain.ParseRule(raw)
		if err != nil || got != want {
			t.Errorf("%q: %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"src:", "src:example.org", "src:192.168.1.1/33", "src:fe80::1%eth0"} {
		if _, err := domain.ParseRule(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, action := range []struct {
		name  string
		proxy bool
	}{{"direct", false}, {"proxy", true}} {
		a := toDirect
		if action.proxy {
			a = toProxy
		}
		r := match([]string{"src:192.168.230.2/32", "203.0.113.0/24"}, a)
		if len(r) != 2 {
			t.Fatalf("expected independent rules, got %d", len(r))
		}
		dst, src := r[0].DefaultOptions, r[1].DefaultOptions
		if len(dst.SourceIPCIDR) != 0 || len(dst.IPCIDR) != 1 || dst.IPCIDR[0] != "203.0.113.0/24" ||
			len(src.IPCIDR) != 0 || len(src.SourceIPCIDR) != 1 || src.SourceIPCIDR[0] != "192.168.230.2/32" || src.RouteOptions.Outbound != a.RouteOptions.Outbound {
			t.Errorf("bad %s rules: %+v", action.name, r)
		}
	}
}
