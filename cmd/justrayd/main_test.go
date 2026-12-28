package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/luynrs/justray/internal/ipc"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func verify(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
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
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	dir, err := ipc.Dir()
	must(t, err)
	must(t, ipc.EnsureDir(dir))
	return dir
}

func TestLifecycle(t *testing.T) {
	if os.Getenv("JUSTRAY_TEST_DAEMON") == "1" {
		main()
		return
	}
	t.Setenv("JUSTRAY_TEST_DAEMON", "1")
	dir := testDir(t)
	client := ipc.New(ipc.Socket(dir))
	start := func(stderr io.Writer) (*exec.Cmd, <-chan struct{}) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestLifecycle$")
		cmd.Stdout, cmd.Stderr = t.Output(), stderr
		must(t, cmd.Start())
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		return cmd, done
	}
	wait := func(cmd *exec.Cmd, done <-chan struct{}, ok bool) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("daemon did not exit")
		}
		verify(t, cmd.ProcessState.Success() == ok, "daemon exit: %s", cmd.ProcessState)
	}
	ready := func() (*exec.Cmd, <-chan struct{}) {
		t.Helper()
		cmd, done := start(t.Output())
		deadline := time.After(10 * time.Second)
		for client.Ping(t.Context()) != nil {
			select {
			case <-done:
				t.Fatal("daemon exited before ready")
			case <-deadline:
				t.Fatal("daemon did not become ready")
			case <-time.After(20 * time.Millisecond):
			}
		}
		return cmd, done
	}
	daemonLog, engineLog := ipc.DaemonLog(dir), ipc.EngineLog(dir)
	must(t, os.WriteFile(daemonLog, []byte("previous run\n"), 0o600))
	must(t, os.WriteFile(engineLog, []byte("previous run\n"), 0o600))
	cmd, done := ready()
	data, err := os.ReadFile(daemonLog)
	verify(t, err == nil && !bytes.Contains(data, []byte("previous run")), "previous daemon log survived startup: %s, %v", daemonLog, err)
	data, err = os.ReadFile(engineLog)
	verify(t, err == nil && !bytes.Contains(data, []byte("previous run")), "previous engine log survived startup: %s, %v", engineLog, err)
	must(t, os.WriteFile(engineLog, []byte("active"), 0o600))
	daemonBefore, err := os.ReadFile(daemonLog)
	must(t, err)
	duplicate, duplicateDone := start(t.Output())
	wait(duplicate, duplicateDone, true)
	data, err = os.ReadFile(daemonLog)
	verify(t, err == nil && bytes.HasPrefix(data, daemonBefore), "running daemon log changed: %q, %v", data, err)
	data, err = os.ReadFile(engineLog)
	verify(t, err == nil && string(data) == "active", "engine log changed: %q, %v", data, err)
	sub, err := client.AddSubscription(t.Context(), "socks://127.0.0.1:19090#saved")
	must(t, err)
	must(t, client.SetCollapsed(t.Context(), sub.SubscriptionID, new(true)))
	must(t, client.SetTun(t.Context(), true))
	must(t, cmd.Process.Kill())
	wait(cmd, done, false)
	cmd, done = ready()
	got, err := client.Snapshot(t.Context())
	must(t, err)
	verify(t, len(got.Nodes) == 1 && sub.AddedNodeID != "" && got.Nodes[0].NodeID == sub.AddedNodeID && got.Status.Tun &&
		len(got.Subscriptions) == 1 && got.Subscriptions[0].Collapsed && got.Subscriptions[0].SubscriptionID == sub.SubscriptionID, "lost committed changes after a crash: %+v", got)
	must(t, client.Shutdown(t.Context()))
	wait(cmd, done, true)
	if runtime.GOOS == "linux" {
		target := filepath.Join(t.TempDir(), "victim")
		must(t, os.WriteFile(target, []byte("untouched"), 0o600))
		must(t, os.Remove(daemonLog))
		must(t, os.Symlink(target, daemonLog))
		cmd, done := start(io.Discard)
		wait(cmd, done, false)
		data, err := os.ReadFile(target)
		verify(t, err == nil && string(data) == "untouched", "daemon followed log symlink: %q, %v", data, err)
	}
}
