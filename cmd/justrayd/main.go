package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/daemon/server"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
	"github.com/luynrs/justray/internal/platform/lock"
	"github.com/luynrs/justray/internal/version"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-v" || os.Args[1] == "--version") {
		fmt.Printf("justrayd %s\n", version.String())
		return
	}

	dir, err := ipc.Dir()
	if err != nil {
		log.Fatal("cannot find config directory: ", err)
	}
	if err := ipc.EnsureDir(dir); err != nil {
		log.Fatal("cannot create config directory: ", err)
	}
	logFile := setupLog(dir)
	defer lock.Close(logFile)
	socket := ipc.Socket(dir)
	for {
		listener, unlock, err := server.Listen(socket)
		if errors.Is(err, server.ErrRunning) {
			log.Info(err)
			return
		}
		if err != nil {
			log.Fatal("cannot listen on ", socket, ": ", err)
		}
		for _, path := range []string{ipc.DaemonLog(dir), ipc.EngineLog(dir)} {
			if err := ipc.ClearLog(path); err != nil {
				log.Warn("cannot clear log: ", path, ": ", err)
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		app, err := core.New(ctx, store.Disk{Dir: dir}, connection.New(ctx, dir, nil), subscription.New(ctx))
		if err != nil {
			cancel()
			_ = listener.Close()
			unlock()
			log.Fatal("cannot start: ", err)
		}
		srv := server.New(ctx, app)
		reservation := restore(app, socket)
		var restart bool
		if reservation == nil {
			restart, err = serve(listener, srv, app)
		}
		cancel()
		shutdown(listener, srv, app, restart || reservation != nil)
		unlock()
		if reservation != nil {
			waitElevated(socket, reservation)
		}
		if err != nil {
			log.Fatal("cannot serve: ", err)
		}
		if !restart {
			return
		}
	}
}

func setupLog(dir string) *os.File {
	logFile, err := ipc.OpenLog(ipc.DaemonLog(dir))
	if err != nil {
		log.Fatal("cannot open daemon log: ", err)
	}
	output := logWriter{logFile}
	stderrInfo, stderrErr := os.Stderr.Stat()
	logInfo, logErr := logFile.Stat()
	mirror := stderrErr != nil || logErr != nil || !os.SameFile(stderrInfo, logInfo)
	if mirror {
		output = append(output, os.Stderr)
	}
	factory := log.NewDefaultFactory(context.Background(), log.Formatter{
		DisableColors: true, FullTimestamp: true, TimestampFormat: "-0700 2006-01-02 15:04:05",
	}, output, "", nil, false)
	if err := factory.Start(); err != nil {
		log.Fatal("cannot start daemon log: ", err)
	}
	log.SetStdLogger(factory.NewLogger("daemon"))
	if mirror {
		if err := debug.SetCrashOutput(logFile, debug.CrashOptions{}); err != nil {
			log.Warn("cannot configure crash output: ", err)
		}
	}
	return logFile
}

func restore(app *core.Core, socket string) *os.File {
	err := app.Restore()
	if err == nil {
		return nil
	}
	if !errors.Is(err, ipc.ErrElevate) {
		log.Fatal("cannot restore state: ", err)
	}
	log.Info("restoring TUN requires elevation")
	path := socket + ".elevation.lock"
	reservation, err := lock.Acquire(path)
	for deadline := time.Now().Add(ipc.Timeout); errors.Is(err, lock.ErrLocked) && time.Now().Before(deadline); {
		time.Sleep(ipc.Poll)
		reservation, err = lock.Acquire(path)
	}
	if err != nil {
		log.Fatal("cannot reserve elevation: ", err)
	}
	if err := elevate.Restart(reservation); err != nil {
		lock.Close(reservation)
		app.RestoreFailed(err)
		return nil
	}
	return reservation
}

func waitElevated(socket string, reservation *os.File) {
	defer lock.Close(reservation)
	ctx, cancel := context.WithTimeout(context.Background(), ipc.Timeout)
	defer cancel()
	for client := ipc.New(socket); client.Ping(ctx) != nil && ctx.Err() == nil; {
		time.Sleep(ipc.Poll)
	}
	if err := ctx.Err(); err != nil {
		log.Fatal("cannot start elevated daemon: ", err)
	}
}

func serve(listener net.Listener, srv *server.Server, app *core.Core) (bool, error) {
	log.Info("listening on ", listener.Addr(), " (version ", version.String(), ")")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	go srv.AutoRefresh()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	select {
	case s := <-sig:
		log.Info("shutting down on ", s)
	case <-app.RestartRequested():
		log.Info("shutting down for elevation")
		return true, nil
	case <-srv.ShutdownRequested():
		log.Info("shutting down on request")
	case err := <-served:
		return false, err
	}
	return false, nil
}

func shutdown(listener net.Listener, srv *server.Server, app *core.Core, restart bool) {
	done := make(chan struct{})
	go func() {
		_ = listener.Close()
		srv.Shutdown()
		app.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(ipc.Wait):
		if restart {
			log.Fatal("shutdown timed out during elevation")
		}
		log.Warn("shutdown timed out")
	}
}

type logWriter []*os.File

func (w logWriter) Write(data []byte) (int, error) {
	record := strconv.Quote(strings.TrimSuffix(string(data), "\n"))
	record = record[1:len(record)-1] + "\n"
	var writeErr error
	for _, file := range w {
		_, err := file.WriteString(record)
		writeErr = errors.Join(writeErr, err)
	}
	if writeErr != nil {
		return 0, writeErr
	}
	return len(data), nil
}
