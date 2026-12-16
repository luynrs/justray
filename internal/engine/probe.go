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
	"time"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/ntp"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
)

func (e *box) Probe(ctx context.Context, nodes []domain.Node, settings domain.Settings, onResult func(int, Result)) error {
	if err := ctx.Err(); err != nil || len(nodes) == 0 {
		return err
	}
	settings, err := settings.Normalize()
	if err != nil {
		return err
	}
	servers := make(map[string][][]int)
	add := func(indices []int) {
		node := nodes[indices[0]]
		server := domain.ServerAddress(strings.ToLower(node.Server), node.Port)
		servers[server] = append(servers[server], indices)
	}
	wireguard := make(map[string][]int)
	for i, node := range nodes {
		if node.Protocol == domain.WG {
			key := outbound.ConfigKey(node)
			wireguard[key] = append(wireguard[key], i)
		} else {
			add([]int{i})
		}
	}
	for _, indices := range wireguard {
		add(indices)
	}
	var active []int
	var current adapter.Outbound
	if len(wireguard) > 0 && e.inst != nil && e.node.Protocol == domain.WG {
		active = wireguard[outbound.ConfigKey(e.node)]
		current = e.proxy().Selected(tagProxy)
	}

	runtimeCtx, cancel := context.WithCancel(withRegistry(ctx))
	defer cancel()
	var instance *sbox.Box
	if current == nil || len(active) != len(nodes) {
		startup := time.AfterFunc(ipc.Wait, cancel)
		instance, err = start(runtimeCtx, *probeConfig(settings))
		stopped := startup.Stop()
		if err != nil {
			return err
		}
		defer func() { _ = instance.Close() }()
		if !stopped {
			return context.DeadlineExceeded
		}
	}
	var workers sync.WaitGroup
	for _, targets := range servers {
		jobs := make(chan []int, len(targets))
		for _, target := range targets {
			jobs <- target
		}
		close(jobs)
		for range min(2, len(targets)) {
			workers.Go(func() {
				for indices := range jobs {
					select {
					case e.probeSlots <- struct{}{}:
					case <-runtimeCtx.Done():
						return
					}
					i := indices[0]
					var dialer adapter.Outbound
					if len(active) > 0 && i == active[0] {
						dialer = current
					}
					result := probe(runtimeCtx, nodes[i], instance, "p"+strconv.Itoa(i), settings.ProbeURL, dialer)
					<-e.probeSlots
					for _, index := range indices {
						if runtimeCtx.Err() != nil {
							return
						}
						onResult(index, result)
					}
				}
			})
		}
	}
	workers.Wait()
	return runtimeCtx.Err()
}

func probe(ctx context.Context, node domain.Node, instance *sbox.Box, tag, probeURL string, dialer adapter.Outbound) Result {
	requestCtx, cancel := context.WithTimeout(ctx, ipc.Wait)
	defer cancel()
	if dialer != nil {
		tag = dialer.Tag()
	}
	requestCtx = adapter.WithContext(requestCtx, &adapter.InboundContext{Outbound: tag})
	var err error
	if dialer == nil {
		var runtime *nodeRuntime
		runtime, err = newRuntime(requestCtx, instance.Router(), instance.LogFactory().NewLogger("probe/"+tag), tag, node)
		if err == nil {
			defer func() { _ = runtime.scope.Close() }()
			err = runtime.start(adapter.ListStartStages[1:]...)
			dialer = runtime
		}
	}
	var latency int
	if err == nil {
		latency, err = delay(requestCtx, dialer, probeURL)
		if errors.Is(err, net.ErrClosed) {
			latency, err = delay(requestCtx, dialer, probeURL)
		}
	}
	if err == nil {
		return Result{Alive: true, Duration: latency}
	}
	result := Result{Failure: "failed", Error: err.Error()}
	if os.IsTimeout(err) || errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
		result.Failure = "t/o"
	}
	return result
}

func delay(ctx context.Context, dialer adapter.Outbound, probeURL string) (int, error) {
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp", M.ParseSocksaddr(addr).Unwrap())
			},
			TLSClientConfig: &tls.Config{
				Time:    ntp.TimeFuncFromContext(ctx),
				RootCAs: adapter.RootPoolFromContext(ctx),
			},
		},
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, probeURL, nil)
	if err != nil {
		return 0, err
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, cmp.Or(errors.Unwrap(err), err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return int(time.Since(started).Milliseconds()), nil
}
