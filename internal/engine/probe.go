package engine

import (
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(nodes) == 0 {
		return nil
	}
	settings, err := settings.Normalize()
	if err != nil {
		return err
	}
	var current adapter.Outbound
	activeKey := ""
	if e.inst != nil && e.node.Protocol == domain.WG {
		managed, _ := e.inst.Outbound().Outbound(tagProxy)
		if runtime := managed.(*proxyOutbound).current.Load(); runtime != nil {
			current = runtime
			activeKey = outbound.ConfigKey(e.node)
		}
	}
	groups := make(map[string][]int)
	for i, node := range nodes {
		key := strconv.Itoa(i)
		if node.Protocol == domain.WG {
			key = outbound.ConfigKey(node)
		}
		groups[key] = append(groups[key], i)
	}
	runtimeCtx, cancel := context.WithCancel(withRegistry(ctx))
	defer cancel()
	var instance *sbox.Box
	if len(groups) != 1 || groups[activeKey] == nil {
		startup := time.AfterFunc(ipc.Wait, cancel)
		instance, err = sbox.New(sbox.Options{Options: *probeConfig(settings), Context: runtimeCtx})
		if instance != nil {
			defer func() { _ = instance.Close() }()
		}
		if err == nil {
			err = instance.Start()
		}
		if !startup.Stop() && err == nil {
			err = context.DeadlineExceeded
		}
		if err == nil {
			err = runtimeCtx.Err()
		}
		if err != nil {
			return err
		}
	}
	servers := make(map[string][][]int)
	for _, indices := range groups {
		node := nodes[indices[0]]
		server := domain.ServerAddress(strings.ToLower(node.Server), node.Port)
		servers[server] = append(servers[server], indices)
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
				for target := range jobs {
					select {
					case e.probeSlots <- struct{}{}:
					case <-runtimeCtx.Done():
						return
					}
					node := nodes[target[0]]
					var dialer adapter.Outbound
					if node.Protocol == domain.WG && outbound.ConfigKey(node) == activeKey {
						dialer = current
					}
					result, err := func() (Result, error) {
						defer func() { <-e.probeSlots }()
						return probe(runtimeCtx, node, instance, "p"+strconv.Itoa(target[0]), settings.ProbeURL, dialer)
					}()
					if err == nil {
						for _, index := range target {
							onResult(index, result)
						}
					}
				}
			})
		}
	}
	workers.Wait()
	return runtimeCtx.Err()
}

func probe(ctx context.Context, node domain.Node, instance *sbox.Box, tag, probeURL string, dialer adapter.Outbound) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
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
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err == nil {
		return Result{Alive: true, Duration: latency}, nil
	}
	result := Result{Failure: "failed", Error: err.Error()}
	if os.IsTimeout(err) || errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
		result.Failure = "t/o"
	}
	return result, nil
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
		if cause := errors.Unwrap(err); cause != nil {
			return 0, cause
		}
		return 0, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return int(time.Since(started).Milliseconds()), nil
}
