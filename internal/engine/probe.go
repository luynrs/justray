package engine

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/ntp"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/device"
)

func groupProbes(nodes []domain.Node, active string) (map[string][][]int, []int) {
	servers := make(map[string][][]int)
	add := func(indices []int) {
		node := nodes[indices[0]]
		server := domain.ServerAddress(strings.ToLower(node.Server), node.Port)
		servers[server] = append(servers[server], indices)
	}
	wireGuardGroups := make(map[string][]int)
	for i, node := range nodes {
		if node.Protocol == domain.WG {
			key := outbound.ConfigKey(node)
			wireGuardGroups[key] = append(wireGuardGroups[key], i)
		} else {
			add([]int{i})
		}
	}
	for _, indices := range wireGuardGroups {
		add(indices)
	}
	return servers, wireGuardGroups[active]
}

func (e *box) Probe(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, Result)) error {
	if err := ctx.Err(); err != nil || len(nodes) == 0 {
		return err
	}
	servers, active := groupProbes(nodes, e.configKey)
	var current adapter.Outbound
	if len(active) > 0 && e.inst != nil {
		current = e.proxy().Selected(tagProxy)
	}

	ctx, cancel := context.WithCancel(withRegistry(ctx))
	defer cancel()
	var inst *sbox.Box
	if current == nil || len(active) != len(nodes) {
		timer := time.AfterFunc(ipc.Wait, cancel)
		var err error
		inst, err = startBox(ctx, base(settings, ""))
		stopped := timer.Stop()
		if err != nil {
			return err
		}
		defer func() { _ = inst.Close() }()
		if !stopped {
			return context.DeadlineExceeded
		}
	}
	check := func(i int) Result {
		var dialer adapter.Outbound
		if len(active) > 0 && i == active[0] {
			dialer = current
		}
		return probe(ctx, nodes[i], inst, "p"+strconv.Itoa(i), settings.ProbeURL, dialer)
	}
	return e.runProbes(ctx, servers, check, onResult)
}

func (e *box) runProbes(ctx context.Context, servers map[string][][]int, check func(int) Result, onResult func(int, Result)) error {
	var workers sync.WaitGroup
	for _, targets := range servers {
		jobs := make(chan []int, len(targets))
		for _, target := range targets {
			jobs <- target
		}
		close(jobs)
		worker := func() {
			for indices := range jobs {
				select {
				case e.probeSlots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				result := check(indices[0])
				<-e.probeSlots
				for _, index := range indices {
					if ctx.Err() != nil {
						return
					}
					onResult(index, result)
				}
			}
		}
		for range min(2, len(targets)) {
			workers.Go(worker)
		}
	}
	workers.Wait()
	return ctx.Err()
}

func probe(ctx context.Context, node domain.Node, inst *sbox.Box, tag, probeURL string, dialer adapter.Outbound) Result {
	ctx, cancel := context.WithTimeout(ctx, ipc.Wait)
	defer cancel()
	outboundTag := tag
	if dialer != nil {
		outboundTag = dialer.Tag()
	}
	ctx = adapter.WithContext(ctx, &adapter.InboundContext{Outbound: outboundTag})
	if dialer == nil {
		config, err := outbound.New(node, outboundTag)
		if err != nil {
			return probeFailure(ctx, err)
		}
		r, err := startRuntime(ctx, inst.Router(), inst.LogFactory().NewLogger("probe/"+outboundTag), outboundTag, config)
		if err != nil {
			return probeFailure(ctx, err)
		}
		defer func() { _ = r.close() }()
		dialer = r
	}
	latency, err := delay(ctx, dialer, probeURL)
	if errors.Is(err, net.ErrClosed) {
		latency, err = delay(ctx, dialer, probeURL)
	}
	if err != nil {
		return probeFailure(ctx, err)
	}
	return Result{Alive: true, Duration: latency}
}

func probeFailure(ctx context.Context, err error) Result {
	timedOut := os.IsTimeout(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)
	for {
		cause := errors.Unwrap(err)
		if cause == nil {
			break
		}
		err = cause
	}
	failure := "failed"
	if timedOut {
		failure = "timeout"
	}
	return Result{Failure: failure, Error: err.Error()}
}

func delay(ctx context.Context, dialer adapter.Outbound, probeURL string) (int, error) {
	var dialed atomic.Bool
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				if dialed.Swap(true) {
					return nil, net.ErrClosed
				}
				return dialer.DialContext(ctx, "tcp", M.ParseSocksaddr(addr).Unwrap())
			},
			TLSClientConfig: &tls.Config{
				Time:    ntp.TimeFuncFromContext(ctx),
				RootCAs: adapter.RootPoolFromContext(ctx),
			},
		},
	}
	defer client.CloseIdleConnections()
	first, err := head(ctx, client, probeURL)
	if err != nil {
		return 0, err
	}
	if second, err := head(ctx, client, probeURL); err == nil {
		first = min(first, second)
	}
	return int(first.Milliseconds()), nil
}

func head(ctx context.Context, client *http.Client, url string) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", device.UserAgent())
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, cmp.Or(errors.Unwrap(err), err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return 0, fmt.Errorf("http status %d", resp.StatusCode)
	}
	return time.Since(started), nil
}
