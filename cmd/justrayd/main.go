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

	berrors "github.com/sagernet/bbolt/errors"
	"github.com/sagernet/sing-box/log"

	"github.com/luynrs/justray/internal/daemon/connection"
	"github.com/luynrs/justray/internal/daemon/core"
	"github.com/luynrs/justray/internal/daemon/server"
	"github.com/luynrs/justray/internal/daemon/store"
	"github.com/luynrs/justray/internal/daemon/subscription"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
	"github.com/luynrs/justray/internal/platform/lock"
	"github.com/luynrs/justray/internal/version"
)

func main() {
	dir, err := ipc.Dir()
	if err != nil {
		log.Fatal("cannot find config directory: ", err)
	}
	if len(os.Args) == 2 && os.Args[1] == "--down" {
		changed, err := store.Disconnect(dir)
		// daemon started after the client's IPC check
		if errors.Is(err, berrors.ErrTimeout) {
			changed, err = ipc.New(ipc.Socket(dir)).Disconnect(context.Background())
		}
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(changed)
		return
	}
	if err := ipc.EnsureDir(dir); err != nil {
		log.Fatal("cannot create config directory: ", err)
	}
	logFile := setupLog(dir)
	defer lock.Close(logFile)
	socket := ipc.Socket(dir)
	reservation, err := run(dir, socket)
	if errors.Is(err, server.ErrRunning) {
		log.Info(err)
	} else if err != nil {
		log.Fatal("daemon failed: ", err)
	} else if reservation != nil {
		waitElevated(socket, reservation)
	}
}

func run(dir, socket string) (*os.File, error) {
	listener, unlock, err := server.Listen(socket)
	if err != nil {
		return nil, err
	}
	defer unlock()
	defer func() { _ = listener.Close() }()
	for _, path := range []string{ipc.DaemonLog(dir), ipc.EngineLog(dir)} {
		if err := ipc.ClearLog(path); err != nil {
			log.Warn("cannot clear log: ", path, ": ", err)
		}
	}
	var target domain.NodeRef
	if len(os.Args) == 4 && os.Args[1] == "--tun" {
		target = domain.NodeRef{SubscriptionID: os.Args[2], NodeID: os.Args[3]}
	}
	var elevationErr error
	for {
		err := serve(dir, listener, target, elevationErr)
		request, ok := err.(*core.ElevationRequired)
		if !ok {
			return nil, err
		}
		reservation, err := restartElevated(socket, request.Target)
		if err == nil {
			return reservation, nil
		}
		target, elevationErr = domain.NodeRef{}, err
	}
}

func serve(dir string, listener *net.UnixListener, target domain.NodeRef, elevationErr error) error {
	db, err := store.Open(dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	app, err := core.New(ctx, db, connection.New(ctx, dir, engine.New), subscription.New(ctx))
	if err != nil {
		return errors.Join(err, db.Close())
	}
	if elevationErr != nil || len(os.Args) != 2 || os.Args[1] != "--no-restore" {
		err = app.Restore(target, elevationErr)
	}
	if err == nil {
		log.Info("listening on ", listener.Addr(), " (version ", version.Version, ")")
		srv := server.New(ctx, app)
		done := make(chan error, 1)
		go func() { done <- srv.Serve(listener) }()
		<-srv.Done()
		timer := time.AfterFunc(ipc.Wait, func() { log.Fatal("shutdown timed out") })
		defer timer.Stop()
		err = <-done
		if ctx.Err() != nil {
			log.Info("shutting down: ", context.Cause(ctx))
			err = nil
		}
	}
	app.Shutdown()
	if closeErr := db.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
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

func restartElevated(socket string, target domain.NodeRef) (*os.File, error) {
	log.Info("requesting TUN permissions")
	path := socket + ".elevation.lock"
	reservation, err := lock.Acquire(path)
	for deadline := time.Now().Add(ipc.Timeout); errors.Is(err, lock.ErrLocked) && time.Now().Before(deadline); {
		time.Sleep(ipc.Poll)
		reservation, err = lock.Acquire(path)
	}
	if err != nil {
		return nil, err
	}
	if err := elevate.Restart(reservation, "--tun", target.SubscriptionID, target.NodeID); err != nil {
		lock.Close(reservation)
		return nil, err
	}
	return reservation, nil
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
