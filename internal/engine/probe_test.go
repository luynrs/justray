package engine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/domain"
)

func TestProbeCanceled(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := New(t.Context(), "").Probe(ctx, []domain.Node{{ID: "node"}}, settings, func(int, Result) {
		t.Error("canceled probe published a result")
	})
	verify(t, errors.Is(err, context.Canceled), "probe error: %v", err)
}

func TestProbeStartError(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.DNS = ""
	err := New(t.Context(), "").Probe(t.Context(), []domain.Node{{
		ID: "node", Protocol: domain.HTTP, Server: "127.0.0.1", Port: 80,
	}}, settings, func(int, Result) {
		t.Error("failed initialization published a result")
	})
	verify(t, err != nil, "runtime initialization failure was lost")
}

func TestProbeHTTPStatus(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	instance := startTestBox(t, withRegistry(t.Context()), base(settings, ""))
	dialer, _ := instance.Outbound().Outbound("direct")
	check := func(status int) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("probe method: %s", r.Method)
			}
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(status)
		}))
		defer server.Close()
		result := probe(t.Context(), domain.Node{}, nil, "direct", server.URL, dialer)
		alive := status < http.StatusBadRequest
		verify(t, result.Alive == alive && (result.Failure == "") == alive && (result.Error == "") == alive && (alive || result.Duration == 0), "HTTP %d: %+v", status, result)
	}
	check(http.StatusNoContent)
	check(http.StatusFound)
	check(http.StatusBadRequest)
	check(http.StatusBadGateway)
}

func TestProbeConcurrencyAndCancellation(t *testing.T) {
	settings, _ := (domain.Settings{}).Normalize()
	settings.ProbeURL = "http://example.test/"
	var mutex sync.Mutex
	var active, peak int
	var perServer, perServerPeak [20]int
	started := make(chan struct{}, 80)
	var nodes []domain.Node
	for serverIndex := range perServer {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mutex.Lock()
			active++
			perServer[serverIndex]++
			peak = max(peak, active)
			perServerPeak[serverIndex] = max(perServerPeak[serverIndex], perServer[serverIndex])
			mutex.Unlock()
			defer func() {
				mutex.Lock()
				active--
				perServer[serverIndex]--
				mutex.Unlock()
			}()
			started <- struct{}{}
			<-r.Context().Done()
		}))
		t.Cleanup(server.Close)
		for range 4 {
			nodes = append(nodes, domain.Node{
				Protocol: domain.HTTP,
				Server:   "127.0.0.1",
				Port:     server.Listener.Addr().(*net.TCPAddr).Port,
			})
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var published atomic.Int32
	finished := make(chan error, 1)
	go func() {
		finished <- New(t.Context(), "").Probe(ctx, nodes, settings, func(int, Result) {
			published.Add(1)
		})
		close(finished)
	}()
	defer func() {
		cancel()
		if err := <-finished; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("probe cleanup: %v", err)
		}
	}()
	for range 32 {
		select {
		case <-started:
		case err := <-finished:
			t.Fatalf("probe ended before reaching the concurrency limit: %v", err)
		case <-ctx.Done():
			t.Fatal("probe did not fill the available slots")
		}
	}
	cancel()
	err := <-finished
	verify(t, errors.Is(err, context.Canceled), "canceled batch: %v", err)
	mutex.Lock()
	defer mutex.Unlock()
	verify(t, peak == 32, "peak concurrent probes: %d, want 32", peak)
	for serverIndex, count := range perServerPeak {
		verify(t, count <= 2, "server %d reached %d concurrent probes, want at most 2", serverIndex, count)
	}
	verify(t, published.Load() == 0, "canceled probes published %d completed results", published.Load())
}
