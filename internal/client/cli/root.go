package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/luynrs/justray/internal/client/cli/detach"
	"github.com/luynrs/justray/internal/client/tui"
	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
	"github.com/luynrs/justray/internal/version"
)

// per-run CLI state
type app struct {
	client   *ipc.Client
	pattern  *regexp.Regexp
	emoji    bool
	terminal style.Terminal
}

var rootCmd = &cobra.Command{
	Use:     filepath.Base(os.Args[0]) + " [command]",
	Long:    "Run JustRay without a command to open the interactive VPN client.",
	Version: version.String(),

	SilenceErrors: true,
	SilenceUsage:  true,
}

const usageTemplate = `{{bold "USAGE"}}
  {{.UseLine}}{{if .HasAvailableSubCommands}}

{{bold "AVAILABLE COMMANDS"}}{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}}  {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableFlags}}

{{bold "FLAGS"}}
{{.Flags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} <command> --help" for more information about a command.{{end}}
`

func init() {
	cobra.MousetrapHelpText = "" // allow launch tui directly
	cobra.EnableCommandSorting = false
	cobra.AddTemplateFunc("bold", style.Bold.Render)
	cobra.AddTemplateFunc("versionBlock", versionBlock)
	rootCmd.SetUsageTemplate(usageTemplate)
	rootCmd.SetVersionTemplate("{{versionBlock}}")
	rootCmd.AddCommand(upCmd, downCmd, stopCmd, probeCmd, statusCmd, subCmd, logsCmd, versionCmd)
}

func Execute() int {
	a := &app{terminal: style.DetectTTY("")}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rootCmd.RunE = func(*cobra.Command, []string) error {
		if _, err := a.initClient(); err != nil {
			return err
		}
		return tui.Run(a.client, func(ctx context.Context) error {
			return a.connect(ctx, true, nil)
		})
	}
	upCmd.Args, probeCmd.Args = a.matchArgs, a.matchArgs
	upCmd.RunE = a.up
	downCmd.RunE = a.down
	stopCmd.RunE = a.stop
	probeCmd.RunE = a.probe
	statusCmd.RunE = a.status
	subAddCmd.RunE = a.add
	subRemoveCmd.RunE = a.remove
	subRefreshCmd.RunE = a.refresh
	subListCmd.RunE = a.list
	for _, cmd := range []*cobra.Command{upCmd, probeCmd, subRemoveCmd, subRefreshCmd} {
		cmd.ValidArgsFunction = a.complete
	}

	rootCmd.SetOut(lipgloss.Writer)
	rootCmd.InitDefaultVersionFlag()
	rootCmd.Flags().Lookup("version").Usage = "Show version"
	rootCmd.InitDefaultCompletionCmd()
	help(rootCmd)

	cmd, err := rootCmd.ExecuteContextC(ctx)
	if err != nil {
		if cmd == stopCmd && errors.Is(err, ipc.ErrNoDaemon) {
			return 2
		}
		if ipc.ErrorType(err) == "canceled" && cmd != stopCmd {
			return 0
		}
		a.fail(err)
		return 1
	}
	return 0
}

func help(c *cobra.Command) {
	c.InitDefaultHelpFlag()
	c.Flags().Lookup("help").Usage = "Show help"
	if c.Name() == "completion" {
		c.Short = "Generate shell completion scripts"
	}
	for _, child := range c.Commands() {
		help(child)
	}
}

func (a *app) initClient() (string, error) {
	dir, err := ipc.Dir()
	if err != nil {
		return "", fmt.Errorf("cannot find config directory: %w", err)
	}
	if a.client == nil {
		a.client = ipc.New(ipc.Socket(dir))
	}
	return dir, nil
}

func (a *app) open(cmd *cobra.Command) (ipc.Snapshot, error) {
	start := cmd != statusCmd && cmd != subListCmd && cmd != downCmd
	if err := a.connect(cmd.Context(), start, cmd.ErrOrStderr()); err != nil {
		return ipc.Snapshot{}, err
	}
	return a.snapshot(cmd.Context())
}

func (a *app) connect(ctx context.Context, startMissing bool, warnings io.Writer) error {
	dir, err := a.initClient()
	if err != nil {
		return err
	}
	if startMissing {
		if err := ipc.EnsureDir(dir); err != nil {
			return fmt.Errorf("cannot create config directory: %w", err)
		}
	}
	socket := ipc.Socket(dir)
	ctx, cancel := context.WithTimeout(ctx, ipc.Wait)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		unlock, err := lock.File(socket + ".client.lock")
		if err == nil {
			defer unlock()
			break
		}
		switch {
		case !startMissing && errors.Is(err, os.ErrNotExist):
			return ipc.ErrNoDaemon
		case !errors.Is(err, lock.ErrLocked):
			return err
		}
		if err := a.client.Ping(ctx); err == nil || errors.Is(err, os.ErrPermission) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(ipc.Poll):
		}
	}
	pingErr := a.client.Ping(ctx)
	if errors.Is(pingErr, context.DeadlineExceeded) {
		pingErr = a.waitForDaemon(ctx, warnings, startMissing)
	}
	start := startMissing && errors.Is(pingErr, ipc.ErrNoDaemon)
	replacing := errors.Is(pingErr, ipc.ErrVersion)
	if !start && !replacing {
		return pingErr
	}
	bin, err := justrayd()
	if err != nil {
		return err
	}
	if replacing {
		if err := ctx.Err(); err != nil {
			return err
		}
		deadline, _ := ctx.Deadline()
		stopCtx, finish := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer finish()
		_ = a.client.Shutdown(stopCtx)
		if err := waitStopped(stopCtx, socket, ipc.Wait); err != nil {
			return fmt.Errorf("cannot restart daemon: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = spawn(bin, dir); err != nil {
		return fmt.Errorf("cannot start daemon: %w", err)
	}
	return a.waitForDaemon(ctx, warnings, true)
}

func spawn(bin, dir string) error {
	errLog, err := ipc.OpenLog(ipc.DaemonLog(dir))
	if err != nil {
		return err
	}
	defer lock.Close(errLog)

	cmd := exec.Command(bin)
	cmd.Stderr = errLog
	detach.Cmd(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // reap the daemon when it exits, or it lingers as a zombie
	return nil
}

func justrayd() (string, error) {
	if runtime.GOOS == "linux" {
		if path, err := exec.LookPath("/run/wrappers/bin/justrayd"); err == nil {
			return path, nil
		}
	}
	if self, err := os.Executable(); err == nil {
		if path, err := exec.LookPath(filepath.Join(filepath.Dir(self), "justrayd")); err == nil {
			return path, nil
		}
	}
	return exec.LookPath("justrayd")
}

func (a *app) waitForDaemon(ctx context.Context, warnings io.Writer, checkStatus bool) error {
	for {
		snapshot, err := a.client.Snapshot(ctx)
		if status := snapshot.Status; checkStatus && err == nil && status.Error != "" {
			if !status.Connected {
				return errors.New(status.Error)
			}
			if warnings != nil {
				_, _ = lipgloss.Fprintln(warnings, style.Yellow.Render("Warning: "+a.clean(status.Error)))
			}
		}
		if err == nil || errors.Is(err, ipc.ErrVersion) || errors.Is(err, os.ErrPermission) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for daemon: %w", ctx.Err())
		case <-time.After(ipc.Poll):
		}
	}
}
