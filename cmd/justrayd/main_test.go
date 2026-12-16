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

func TestLifecycle(t *testing.T) {
	if os.Getenv("JUSTRAY_TEST_DAEMON") == "1" {
		main()
		return
	}
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "jr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	for _, key := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	t.Setenv("JUSTRAY_TEST_DAEMON", "1")
	dir, err := ipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := ipc.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	client := ipc.New(ipc.Socket(dir))
	start := func(stderr io.Writer) (*exec.Cmd, <-chan struct{}) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLifecycle$")
		cmd.Stdout, cmd.Stderr = t.Output(), stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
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
	for _, crash := range []bool{false, true, false} {
		for _, path := range []string{ipc.DaemonLog(dir), ipc.EngineLog(dir)} {
			if err := os.WriteFile(path, []byte("previous run\n"), 0o600); err != nil {
				t.Fatal(err)
			}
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
		for _, path := range []string{ipc.DaemonLog(dir), ipc.EngineLog(dir)} {
			data, err := os.ReadFile(path)
			if err != nil || bytes.Contains(data, []byte("previous run")) {
				t.Fatalf("previous log survived startup: %s, %v", path, err)
			}
		}
		if err := os.WriteFile(ipc.EngineLog(dir), []byte("beep boop"), 0o600); err != nil {
			t.Fatal(err)
		}
		daemonLog, err := os.ReadFile(ipc.DaemonLog(dir))
		if err != nil {
			t.Fatal(err)
		}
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
		if err != nil {
			t.Fatal(err)
		}
		wait(cmd, done, !crash)
	}
	if runtime.GOOS == "linux" {
		target := filepath.Join(home, "victim")
		requireNoError(t, os.WriteFile(target, []byte("untouched"), 0o600))
		requireNoError(t, os.Remove(ipc.DaemonLog(dir)))
		requireNoError(t, os.Symlink(target, ipc.DaemonLog(dir)))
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
