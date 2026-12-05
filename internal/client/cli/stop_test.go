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
	"strings"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/daemon/server"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
	"github.com/luynrs/justray/internal/version"
)

func TestStop(t *testing.T) {
	if os.Getenv("JUSTRAY_TEST_COMMAND") == "stop" {
		rootCmd.SetArgs([]string{"stop"})
		os.Exit(Execute())
	}
	if reply := os.Getenv("JUSTRAY_TEST_REPLY"); reply != "" {
		dir, err := ipc.Dir()
		if err != nil {
			t.Fatal(err)
		}
		if reply == "real" {
			version.Version = "999.0.0"
			srv := startTestDaemon(t, dir, nil)
			fmt.Println("ready")
			<-srv.ShutdownRequested()
			return
		}
		listener, unlock, err := server.Listen(ipc.Socket(dir))
		if err != nil {
			t.Fatal(err)
		}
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
	for name, reply := range map[string]string{
		"old":          `{"OK":true,"Result":"pong","Error":""}`,
		"incompatible": "real",
	} {
		t.Run(name, func(t *testing.T) {
			dir := testConfigDir(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStop$")
			cmd.Env = append(os.Environ(), "JUSTRAY_TEST_REPLY="+reply)
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			defer func() { _ = cmd.Process.Kill(); <-done }()
			if line, err := bufio.NewReader(pipe).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("daemon startup: %q, %v", line, err)
			}
			cli := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStop$")
			cli.Env = append(os.Environ(), "JUSTRAY_TEST_COMMAND=stop")
			out, err := cli.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "Daemon stopped") {
				t.Fatalf("stop failed: %s, %v", out, err)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("daemon did not exit after stop")
			}
			if err := ipc.New(ipc.Socket(dir)).Ping(ctx); !errors.Is(err, ipc.ErrNoDaemon) {
				t.Fatalf("daemon still responds: %v", err)
			}
		})
	}
}

func TestWaitStopped(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")
	unlock, err := lock.File(socket + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if unlock != nil {
			unlock()
		}
	})
	if err := waitStopped(context.Background(), socket, 10*time.Millisecond); err == nil {
		t.Fatal("reported stopped while lock is held")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitStopped(ctx, socket, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	unlock()
	unlock = nil
	if err := waitStopped(context.Background(), socket, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestConnectLocked(t *testing.T) {
	dir := testConfigDir(t)
	unlock, err := lock.File(ipc.Socket(dir) + ".client.lock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	startTestDaemon(t, dir, errors.New("restore failed"))
	if err := (&app{}).connect(t.Context(), true, nil); err != nil {
		t.Fatalf("available daemon with a restore error: %v", err)
	}
}

func startTestDaemon(t *testing.T, dir string, initErr error) *server.Server {
	t.Helper()
	listener, release, err := server.Listen(ipc.Socket(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		release()
	})
	conn := connection.New(t.Context(), dir, nil)
	if initErr != nil {
		conn.SetError(initErr)
	}
	daemonCore, err := core.New(t.Context(), store.Disk{Dir: dir}, conn, subscription.New(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(daemonCore.Shutdown)
	daemon := server.New(t.Context(), daemonCore)
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(listener) }()
	t.Cleanup(func() {
		daemon.Shutdown()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return daemon
}

func testConfigDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "jr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(key, home)
	}
	dir, err := ipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := ipc.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
