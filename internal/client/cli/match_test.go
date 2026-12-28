package cli

import (
	"errors"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func verify(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func TestMatch(t *testing.T) {
	a := &app{}
	items := ipc.Snapshot{Nodes: []ipc.Node{{NodeID: "74df0a1f", Name: "Frankfurt am Main"}, {NodeID: "9e96741d", Name: "Frankfurt am Main gRPC"}, {NodeID: "7e022a3a", Name: "Prague"}}}
	check := func(key, want string) {
		t.Helper()
		got, err := a.match(upCmd, key, items)
		must(t, err)
		verify(t, got.name == want, "match(%q) = %q, want %q", key, got.name, want)
	}
	check("7E022A3A", "Prague")
	check("7E02", "Prague")
	check("PRAGUE", "Prague")
	check("grpc", "Frankfurt am Main gRPC")
	check("Frankfurt am Main", "Frankfurt am Main")
	dupes := ipc.Snapshot{Nodes: []ipc.Node{{NodeID: "4ddbbffc", Name: "Renew your plan"}, {NodeID: "4ddbbffc", Name: "t.me/bot"}}}
	got, err := a.match(upCmd, "4ddbbffc", dupes)
	verify(t, err == nil && got.name == "Renew your plan", "shared id: got %q, %v; want the first hit, nil", got.name, err)
	_, err = a.match(upCmd, "", items)
	verify(t, errors.Is(err, errNotFound), "match empty key: %v", err)
	_, err = a.match(upCmd, "zzz", items)
	verify(t, errors.Is(err, errNotFound), "match unknown key: %v", err)
	_, err = a.match(upCmd, "frankfurt", items)
	verify(t, err != nil && !errors.Is(err, errNotFound), "match ambiguous key: %v", err)
}

func TestTargets(t *testing.T) {
	a := &app{}
	s := ipc.Snapshot{
		Subscriptions: []ipc.Subscription{{SubscriptionID: "default", Name: "Default"}, {SubscriptionID: "abcd1234", Name: "Paris Premium", Refreshable: true}},
		Nodes:         []ipc.Node{{SubscriptionID: "default", NodeID: "123456789abc", Name: "DE"}, {SubscriptionID: "default", NodeID: "23456789abcd", Name: "🇫🇷 Paris"}, {SubscriptionID: "abcd1234", NodeID: "3456789abcde", Name: "Remote"}},
	}
	commands := []*cobra.Command{upCmd, probeCmd, subRemoveCmd}
	checkNode := func(key string, want ipc.Node) {
		t.Helper()
		for _, cmd := range commands {
			got, err := a.match(cmd, key, s)
			verify(t, err == nil && got.NodeRef == want.Ref(), "%s %q: %+v, %v", cmd.Name(), key, got, err)
		}
	}
	checkNode("DE", s.Nodes[0])
	checkNode("Paris", s.Nodes[1])
	checkNode("🇫🇷 Paris", s.Nodes[1])
	checkNode("23456789", s.Nodes[1])
	checkNode("23456789ABCD", s.Nodes[1])
	rejectNode := func(cmd *cobra.Command, key string) {
		t.Helper()
		_, err := a.match(cmd, key, s)
		verify(t, errors.Is(err, errNotFound), "%s %q: %v", cmd.Name(), key, err)
	}
	rejectNode(subRemoveCmd, "DEFA")
	rejectNode(subRemoveCmd, "Par")
	rejectNode(subRemoveCmd, "1234")
	rejectNode(subRemoveCmd, "123456789")
	rejectNode(subRemoveCmd, "Remote")
	rejectNode(subRemoveCmd, "3456789a")
	s.Subscriptions[1].Name = "DE Europe"
	got, err := a.match(subRefreshCmd, "DE", s)
	verify(t, err == nil && got.SubscriptionID == "abcd1234", "refresh DE: %+v, %v", got, err)
	s.Subscriptions[1].Name = "Default"
	got, err = a.match(subRefreshCmd, "default", s)
	verify(t, err == nil && got.SubscriptionID == "abcd1234", "refresh default: %+v, %v", got, err)
	s.Subscriptions[1].Name = "Default Plus"
	got, err = a.match(subRefreshCmd, "default", s)
	verify(t, err != nil, "refresh default matched %+v", got)
	rejectAmbig := func(key string) {
		t.Helper()
		for _, cmd := range []*cobra.Command{probeCmd, subRemoveCmd} {
			_, err := a.match(cmd, key, s)
			verify(t, err != nil && !errors.Is(err, errNotFound), "%s %q: expected ambiguity, got %v", cmd.Name(), key, err)
		}
	}
	s.Subscriptions[1].Name = "Paris"
	rejectAmbig("Paris")
	s.Subscriptions[1].Name = "23456789"
	rejectAmbig("23456789")
	s.Subscriptions[1].Name = "23456789abcd"
	rejectAmbig("23456789abcd")
	s.Nodes[0].NodeID = "23456789ffff"
	_, err = a.match(subRemoveCmd, "23456789", s)
	verify(t, err != nil && !errors.Is(err, errNotFound), "shared short ID: %v", err)
	s.Nodes[0].NodeID = ""
	s.Subscriptions[1].Name = "DE"
	_, err = a.match(subRemoveCmd, "DE", s)
	verify(t, err != nil && !errors.Is(err, errNotFound), "node without ID: %v", err)
}

func TestLookup(t *testing.T) {
	nodes := []ipc.Node{{NodeID: "node1", SubscriptionID: "sub1", Name: "Node 1"}, {NodeID: "node2", SubscriptionID: "sub2", Name: "Node 2"}}
	n := lookup(domain.NodeRef{SubscriptionID: "sub1", NodeID: "node1"}, nodes)
	verify(t, n.Name == "Node 1", "lookup = %+v, want Node 1", n)
	n = lookup(domain.NodeRef{NodeID: "node2"}, nodes)
	verify(t, n.Name == "Node 2", "lookup without sub = %+v, want Node 2", n)
	n = lookup(domain.NodeRef{SubscriptionID: "sub1", NodeID: "unknown"}, nodes)
	verify(t, n.NodeID == "", "lookup unknown = %+v, want empty", n)
	s := ipc.Snapshot{Nodes: nodes, Selected: domain.NodeRef{NodeID: "node2"}}
	_, err := (&app{}).upNode(nil, s)
	verify(t, errors.Is(err, errNotFound), "resumed an incomplete selection: %v", err)
}

func TestMatchRegex(t *testing.T) {
	items := ipc.Snapshot{Nodes: []ipc.Node{{NodeID: "1", Name: "🇩🇪 Castor  "}, {NodeID: "2", Name: "🇩🇪 Frankfurt"}, {NodeID: "3", Name: "🇬🇧 London"}}}
	a := &app{}
	cmd := &cobra.Command{}
	cmd.Flags().Bool("regex", true, "")
	check := func(pattern, want string) {
		t.Helper()
		must(t, a.matchArgs(cmd, []string{pattern}))
		got, err := a.match(upCmd, pattern, items)
		verify(t, err == nil && got.NodeID == want, "match(%q, regex) = %q, %v; want %q", pattern, got.NodeID, err, want)
	}
	check(`^🇬🇧`, "3")
	check(`^castor$`, "1")
	check(`Castor$`, "1")
	reject := func(pattern string) {
		t.Helper()
		must(t, a.matchArgs(cmd, []string{pattern}))
		_, err := a.match(upCmd, pattern, items)
		verify(t, err != nil, "match(%q, regex): want error", pattern)
	}
	reject(`LONDON`)
	reject(`zzz`)
	reject(`^🇩🇪`)
	verify(t, a.matchArgs(cmd, nil) != nil, "regex accepted no arguments")
	verify(t, a.matchArgs(cmd, []string{""}) != nil, "regex accepted an empty pattern")
	verify(t, a.matchArgs(cmd, []string{"["}) != nil, "regex accepted an invalid pattern")
	verify(t, a.matchArgs(cmd, []string{"a", "b"}) != nil, "regex accepted multiple patterns")
}
