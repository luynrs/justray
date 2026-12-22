package cli

import (
	"errors"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func TestMatch(t *testing.T) {
	a := &app{}
	items := ipc.Snapshot{Nodes: []ipc.Node{
		{NodeID: "74df0a1f", Name: "Frankfurt am Main"},
		{NodeID: "9e96741d", Name: "Frankfurt am Main gRPC"},
		{NodeID: "7e022a3a", Name: "Prague"},
	}}

	for _, tc := range []struct {
		key, want string
	}{
		{"7e022a3a", "Prague"},
		{"7E022A3A", "Prague"},
		{"7E02", "Prague"},
		{"prague", "Prague"},
		{"PRAGUE", "Prague"},
		{"grpc", "Frankfurt am Main gRPC"},
		{"Frankfurt am Main", "Frankfurt am Main"},
	} {
		got, err := a.match(upCmd, tc.key, items)
		if err != nil {
			t.Errorf("match(%q): %v", tc.key, err)
		} else if got.name != tc.want {
			t.Errorf("match(%q) = %q, want %q", tc.key, got.name, tc.want)
		}
	}

	dupes := ipc.Snapshot{Nodes: []ipc.Node{{NodeID: "4ddbbffc", Name: "Renew your plan"}, {NodeID: "4ddbbffc", Name: "t.me/bot"}}}
	if got, err := a.match(upCmd, "4ddbbffc", dupes); err != nil || got.name != "Renew your plan" {
		t.Errorf("shared id: got %q, %v; want the first hit, nil", got.name, err)
	}

	for _, key := range []string{"", "zzz"} {
		if _, err := a.match(upCmd, key, items); !errors.Is(err, errNotFound) {
			t.Errorf("match(%q): want notFoundError, got %v", key, err)
		}
	}
	if _, err := a.match(upCmd, "frankfurt", items); err == nil || errors.Is(err, errNotFound) {
		t.Errorf("match(frankfurt): want ambiguity error, got %v", err)
	}
}

func TestTargets(t *testing.T) {
	a := &app{}
	s := ipc.Snapshot{
		Subscriptions: []ipc.Subscription{
			{SubscriptionID: "default", Name: "Default"},
			{SubscriptionID: "abcd1234", Name: "Paris Premium", Refreshable: true},
		},
		Nodes: []ipc.Node{
			{SubscriptionID: "default", NodeID: "123456789abc", Name: "DE"},
			{SubscriptionID: "default", NodeID: "23456789abcd", Name: "🇫🇷 Paris"},
			{SubscriptionID: "abcd1234", NodeID: "3456789abcde", Name: "Remote"},
		},
	}
	for _, cmd := range []*cobra.Command{upCmd, probeCmd, subRemoveCmd} {
		for key, i := range map[string]int{"DE": 0, "Paris": 1, "🇫🇷 Paris": 1, "23456789": 1, "23456789ABCD": 1} {
			got, err := a.match(cmd, key, s)
			if err != nil || got.NodeRef != s.Nodes[i].Ref() {
				t.Errorf("%s %q: %+v, %v", cmd.Name(), key, got, err)
			}
		}
	}
	for _, key := range []string{"DEFA", "Par", "1234", "123456789", "Remote", "3456789a"} {
		if _, err := a.match(subRemoveCmd, key, s); !errors.Is(err, errNotFound) {
			t.Errorf("remove %q: %v", key, err)
		}
	}
	for key, name := range map[string]string{"DE": "DE Europe", "default": "Default"} {
		s.Subscriptions[1].Name = name
		if got, err := a.match(subRefreshCmd, key, s); err != nil || got.SubscriptionID != "abcd1234" {
			t.Errorf("refresh %q: %+v, %v", key, got, err)
		}
	}
	s.Subscriptions[1].Name = "Default Plus"
	if got, err := a.match(subRefreshCmd, "default", s); err == nil {
		t.Errorf("refresh default matched %+v", got)
	}
	for _, key := range []string{"Paris", "23456789", "23456789abcd"} {
		s.Subscriptions[1].Name = key
		for _, cmd := range []*cobra.Command{probeCmd, subRemoveCmd} {
			if _, err := a.match(cmd, key, s); err == nil || errors.Is(err, errNotFound) {
				t.Errorf("%s %q: expected ambiguity, got %v", cmd.Name(), key, err)
			}
		}
	}
	s.Nodes[0].NodeID = "23456789ffff"
	if _, err := a.match(subRemoveCmd, "23456789", s); err == nil || errors.Is(err, errNotFound) {
		t.Errorf("expected ambiguity for a shared short ID, got %v", err)
	}
	s.Nodes[0].NodeID = ""
	s.Subscriptions[1].Name = "DE"
	if _, err := a.match(subRemoveCmd, "DE", s); err == nil || errors.Is(err, errNotFound) {
		t.Errorf("expected ambiguity with a node missing its ID, got %v", err)
	}
}

func TestLookup(t *testing.T) {
	nodes := []ipc.Node{
		{NodeID: "node1", SubscriptionID: "sub1", Name: "Node 1"},
		{NodeID: "node2", SubscriptionID: "sub2", Name: "Node 2"},
	}
	if n := lookup(domain.NodeRef{SubscriptionID: "sub1", NodeID: "node1"}, nodes); n.Name != "Node 1" {
		t.Fatalf("lookup = %+v, want Node 1", n)
	}
	if n := lookup(domain.NodeRef{SubscriptionID: "", NodeID: "node2"}, nodes); n.Name != "Node 2" {
		t.Fatalf("lookup without sub = %+v, want Node 2", n)
	}
	if n := lookup(domain.NodeRef{SubscriptionID: "sub1", NodeID: "unknown"}, nodes); n.NodeID != "" {
		t.Fatalf("lookup unknown = %+v, want empty", n)
	}
}

func TestJSONFlags(t *testing.T) {
	if f := statusCmd.Flags().Lookup("json"); f == nil {
		t.Error("statusCmd missing --json flag")
	}
	if f := subListCmd.Flags().Lookup("json"); f == nil {
		t.Error("subListCmd missing --json flag")
	}
}

func TestMatchRegex(t *testing.T) {
	items := ipc.Snapshot{Nodes: []ipc.Node{
		{NodeID: "1", Name: "🇩🇪 Castor  "},
		{NodeID: "2", Name: "🇩🇪 Frankfurt"},
		{NodeID: "3", Name: "🇬🇧 London"},
	}}
	a := &app{}
	cmd := &cobra.Command{}
	cmd.Flags().Bool("regex", true, "")
	for pattern, want := range map[string]string{`^🇬🇧`: "3", `^castor$`: "1", `Castor$`: "1"} {
		must(t, a.matchArgs(cmd, []string{pattern}))
		if got, err := a.match(upCmd, pattern, items); err != nil || got.NodeID != want {
			t.Errorf("match(%q, regex) = %q, %v; want %q", pattern, got.NodeID, err, want)
		}
	}
	for _, pattern := range []string{`LONDON`, `zzz`, `^🇩🇪`} {
		must(t, a.matchArgs(cmd, []string{pattern}))
		if _, err := a.match(upCmd, pattern, items); err == nil {
			t.Errorf("match(%q, regex): want error", pattern)
		}
	}
	for _, args := range [][]string{nil, {""}, {"["}, {"a", "b"}} {
		if err := a.matchArgs(cmd, args); err == nil {
			t.Errorf("expected regex error for %q", args)
		}
	}
	for _, cmd := range []*cobra.Command{upCmd, probeCmd} {
		if f := cmd.Flags().Lookup("regex"); f == nil || f.Shorthand != "r" {
			t.Errorf("%s missing -r/--regex flag", cmd.Name())
		}
	}
}
