package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

var errNotFound = errors.New("not found")

func (a *app) matchArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.MaximumNArgs(1)(cmd, args); err != nil {
		return err
	}
	a.pattern = nil
	if regex, _ := cmd.Flags().GetBool("regex"); !regex {
		return nil
	}
	if len(args) == 0 || args[0] == "" {
		return errors.New("missing regex pattern")
	}
	pattern := args[0]
	if !strings.ContainsFunc(pattern, unicode.IsUpper) {
		pattern = "(?i)" + pattern
	}
	var err error
	if a.pattern, err = regexp.Compile(pattern); err != nil {
		return fmt.Errorf("invalid regex: %w", err)
	}
	return nil
}

type target struct {
	domain.NodeRef
	id, name string
}

func targets(cmd *cobra.Command, s ipc.Snapshot) (string, iter.Seq[target]) {
	noun := "subscription or node"
	var manual map[string]bool
	switch cmd {
	case upCmd:
		noun, s.Subscriptions = "node", nil
	case subRefreshCmd:
		noun, s.Nodes = "subscription", nil
	case subRemoveCmd:
		manual = make(map[string]bool)
	}
	return noun, func(yield func(target) bool) {
		for _, sub := range s.Subscriptions {
			if cmd == subRefreshCmd && !sub.Refreshable {
				continue
			}
			if manual != nil && !sub.Refreshable {
				manual[sub.SubscriptionID] = true
			}
			if !yield(target{domain.NodeRef{SubscriptionID: sub.SubscriptionID}, sub.SubscriptionID, sub.Name}) {
				return
			}
		}
		for _, n := range s.Nodes {
			if manual != nil && !manual[n.SubscriptionID] {
				continue
			}
			if !yield(target{n.Ref(), n.NodeID, n.Name}) {
				return
			}
		}
	}
}

func (a *app) matchOrAll(cmd *cobra.Command, args []string, all string) (target, error) {
	if len(args) == 0 {
		return target{name: all}, nil
	}
	return a.match(cmd, args[0], a.snapshot)
}

func (a *app) match(cmd *cobra.Command, key string, s ipc.Snapshot) (target, error) {
	noun, items := targets(cmd, s)
	if key == "" {
		return target{}, fmt.Errorf("%s %w", noun, errNotFound)
	}

	lower := strings.ToLower(key)
	var hits, partial []target
	for item := range items {
		raw := item.name
		item.name = a.clean(raw)
		id := strings.ToLower(item.id)
		switch {
		case a.pattern != nil:
			if a.pattern.MatchString(item.name) || raw != item.name && a.pattern.MatchString(style.Terminal(false).Sanitize(raw, true)) {
				hits = append(hits, item)
			}
		case cmd == upCmd && id == lower:
			return item, nil
		case id == lower, shortID(id) == lower, strings.EqualFold(item.name, key), strings.EqualFold(raw, key):
			hits = append(hits, item)
		case cmd == subRemoveCmd, len(hits) > 0:
			continue
		case strings.HasPrefix(id, lower), strings.Contains(strings.ToLower(item.name), lower),
			raw != item.name && strings.Contains(strings.ToLower(raw), lower):
			partial = append(partial, item)
		}
	}
	if len(hits) == 0 && cmd == subRefreshCmd {
		for _, sub := range s.Subscriptions {
			if !sub.Refreshable && (strings.EqualFold(key, sub.SubscriptionID) || strings.EqualFold(key, sub.Name)) {
				return target{}, fmt.Errorf("subscription cannot be refreshed: %s", cmp.Or(a.clean(sub.Name), sub.SubscriptionID))
			}
		}
	}
	if len(hits) == 0 {
		hits = partial
	}
	switch len(hits) {
	case 0:
		return target{}, fmt.Errorf("%s %w: %s", noun, errNotFound, key)
	case 1:
		if hits[0].id == "" {
			return target{}, fmt.Errorf("missing ID: %s", hits[0].name)
		}
		return hits[0], nil
	}
	names := make([]string, len(hits))
	for i, h := range hits {
		names[i] = fmt.Sprintf("%s (%s)", h.name, cmp.Or(shortID(h.id), "missing ID"))
	}
	return target{}, fmt.Errorf("ambiguous %s: %s (%s)", noun, key, strings.Join(names, ", "))
}

func (a *app) complete(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if _, err := a.initClient(); err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), ipc.Check)
	defer cancel()
	snapshot, err := a.client.Snapshot(ctx)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	a.configureOutput(snapshot.Settings)
	var names []string
	_, items := targets(cmd, snapshot)
	for item := range items {
		if item.id != "" {
			names = append(names, cmp.Or(a.clean(item.name), item.id))
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
