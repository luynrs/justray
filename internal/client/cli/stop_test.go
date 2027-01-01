package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/daemon/server"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
	"github.com/luynrs/justray/internal/version"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "jr-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	for _, key := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	dir, err := ipc.Dir()
	must(t, err)
	must(t, ipc.EnsureDir(dir))
	return dir
}

func TestStop(t *testing.T) {
	if reply := os.Getenv("JUSTRAY_TEST_REPLY"); reply != "" {
		dir, err := ipc.Dir()
		must(t, err)
		if reply == "real" {
			version.Version = "999.0.0"
			done := startTestDaemon(t, dir, nil)
			fmt.Println("ready")
			<-done
			return
		}
		listener, unlock, err := server.Listen(ipc.Socket(dir))
		must(t, err)
		defer unlock()
		defer func() { _ = listener.Close() }()
		fmt.Println("ready")
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			var req struct{ Method string }
			if json.NewDecoder(conn).Decode(&req) == nil {
				_, _ = io.WriteString(conn, reply+"\n")
				if req.Method == "Shutdown" {
					_ = conn.Close()
					return
				}
			}
			_ = conn.Close()
		}
	}
	check := func(reply string) {
		dir := testDir(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStop$")
		cmd.Env = append(os.Environ(), "JUSTRAY_TEST_REPLY="+reply)
		pipe, err := cmd.StdoutPipe()
		must(t, err)
		must(t, cmd.Start())
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		defer func() { _ = cmd.Process.Kill(); <-done }()
		line, err := bufio.NewReader(pipe).ReadString('\n')
		verify(t, err == nil && line == "ready\n", "daemon startup: %q, %v", line, err)
		a := &app{client: ipc.New(ipc.Socket(dir))}
		_, err = a.client.Current(ctx)
		verify(t, errors.Is(err, ipc.ErrVersion), "incompatible daemon: %v", err)
		must(t, a.shutdown(ctx, dir))
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("daemon did not exit after stop")
		}
	}
	check(`{"OK":true,"Result":"pong","Error":""}`)
	check("real")
}

func TestWaitStopped(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")
	file, err := lock.Acquire(socket + ".lock")
	must(t, err)
	t.Cleanup(func() { lock.Close(file) })
	verify(t, waitStopped(context.Background(), socket, 10*time.Millisecond) != nil, "reported stopped while lock is held")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = waitStopped(ctx, socket, time.Second)
	verify(t, errors.Is(err, context.Canceled), "expected context.Canceled, got %v", err)
	lock.Close(file)
	must(t, waitStopped(context.Background(), socket, time.Second))
}

func TestConnectLocked(t *testing.T) {
	dir := testDir(t)
	file, err := lock.Acquire(ipc.Socket(dir) + ".client.lock")
	must(t, err)
	t.Cleanup(func() { lock.Close(file) })
	ctx, cancel := context.WithTimeout(t.Context(), ipc.Poll)
	defer cancel()
	_, err = (&app{}).ensureDaemon(ctx, statusCmd)
	verify(t, errors.Is(err, context.DeadlineExceeded), "status did not wait for the restart: %v", err)
	startTestDaemon(t, dir, errors.New("restore failed"))
	_, err = (&app{}).ensureDaemon(t.Context(), rootCmd)
	verify(t, err == nil, "available daemon with a restore error: %v", err)
}

func startTestDaemon(t *testing.T, dir string, initErr error) <-chan struct{} {
	t.Helper()
	listener, release, err := server.Listen(ipc.Socket(dir))
	must(t, err)
	t.Cleanup(func() {
		_ = listener.Close()
		release()
	})
	conn := connection.New(t.Context(), dir, engine.New)
	if initErr != nil {
		conn.SetError(initErr)
	}
	db, err := store.Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	app, err := core.New(t.Context(), db, conn, subscription.New(t.Context()))
	must(t, err)
	t.Cleanup(app.Shutdown)
	ctx, cancel := context.WithCancel(t.Context())
	daemon := server.New(ctx, app)
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return daemon.Done()
}
