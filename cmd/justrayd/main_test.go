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

func TestLifecycle(t *testing.T) {
	if os.Getenv("JUSTRAY_TEST_DAEMON") == "1" {
		main()
		return
	}
	t.Setenv("JUSTRAY_TEST_DAEMON", "1")
	dir := testDir(t)
	client := ipc.New(ipc.Socket(dir))
	start := func(stderr io.Writer) (*exec.Cmd, <-chan struct{}) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLifecycle$")
		cmd.Stdout, cmd.Stderr = t.Output(), stderr
		must(t, cmd.Start())
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-done
		})
		return cmd, done
	}
	wait := func(cmd *exec.Cmd, done <-chan struct{}, ok bool) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("daemon did not exit")
		}
		if cmd.ProcessState.Success() != ok {
			t.Fatalf("daemon exit: %s", cmd.ProcessState)
		}
	}
	logs := []string{ipc.DaemonLog(dir), ipc.EngineLog(dir)}
	for _, crash := range []bool{false, true, false} {
		for _, path := range logs {
			must(t, os.WriteFile(path, []byte("previous run\n"), 0o600))
		}
		cmd, done := start(t.Output())
		end := time.Now().Add(10 * time.Second)
		for client.Ping(t.Context()) != nil {
			select {
			case <-done:
				t.Fatal("daemon exited before ready")
			default:
			}
			if time.Now().After(end) {
				t.Fatal("daemon did not become ready")
			}
			time.Sleep(20 * time.Millisecond)
		}
		for _, path := range logs {
			data, err := os.ReadFile(path)
			if err != nil || bytes.Contains(data, []byte("previous run")) {
				t.Fatalf("previous log survived startup: %s, %v", path, err)
			}
		}
		must(t, os.WriteFile(ipc.EngineLog(dir), []byte("beep boop"), 0o600))
		daemonLog, err := os.ReadFile(ipc.DaemonLog(dir))
		must(t, err)
		duplicate, duplicateDone := start(t.Output())
		wait(duplicate, duplicateDone, true)
		if data, err := os.ReadFile(ipc.DaemonLog(dir)); err != nil || !bytes.HasPrefix(data, daemonLog) {
			t.Fatalf("running daemon log changed: %q, %v", data, err)
		}
		if data, err := os.ReadFile(ipc.EngineLog(dir)); err != nil || string(data) != "beep boop" {
			t.Fatalf("engine log changed: %q, %v", data, err)
		}
		if crash {
			err = cmd.Process.Kill()
		} else {
			err = client.Shutdown(t.Context())
		}
		must(t, err)
		wait(cmd, done, !crash)
	}
	if runtime.GOOS == "linux" {
		target := filepath.Join(t.TempDir(), "victim")
		must(t, os.WriteFile(target, []byte("untouched"), 0o600))
		must(t, os.Remove(ipc.DaemonLog(dir)))
		must(t, os.Symlink(target, ipc.DaemonLog(dir)))
		var stderr bytes.Buffer
		cmd, done := start(&stderr)
		wait(cmd, done, false)
		if data, err := os.ReadFile(target); err != nil || string(data) != "untouched" {
			t.Fatalf("daemon followed log symlink: %q, %v", data, err)
		}
		if !bytes.Contains(stderr.Bytes(), []byte("FATAL")) || !bytes.Contains(stderr.Bytes(), []byte("cannot open daemon log:")) {
			t.Fatalf("fatal error missing from stderr when log is a symlink: %q", stderr.String())
		}
	}
}
