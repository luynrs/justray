package cli

import (
	"context"
	"errors"
	"fmt"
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

type app struct {
	client   *ipc.Client
	snapshot ipc.Snapshot
	pattern  *regexp.Regexp
	emoji    bool
	terminal style.Terminal
}

var rootCmd = &cobra.Command{
	Use:     filepath.Base(os.Args[0]) + " [command]",
	Long:    "Run JustRay without a command to open the interactive VPN client.",
	Version: version.Version,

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
	cobra.MousetrapHelpText = "" // allow direct tui launch
	cobra.EnableCommandSorting = false
	cobra.AddTemplateFunc("bold", style.Bold.Render)
	cobra.AddTemplateFunc("versionBlock", versionBlock)
	rootCmd.SetUsageTemplate(usageTemplate)
	rootCmd.SetVersionTemplate("{{versionBlock}}\n")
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
			_, err := a.ensureDaemon(ctx, rootCmd)
			return err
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
	for _, cmd := range []*cobra.Command{probeCmd, statusCmd, subAddCmd, subRemoveCmd, subRefreshCmd, subListCmd} {
		cmd.PreRunE = a.open
	}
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

func (a *app) open(cmd *cobra.Command, _ []string) error {
	s, err := a.ensureDaemon(cmd.Context(), cmd)
	if err != nil {
		return err
	}
	a.snapshot = s
	a.configureOutput(s.Settings)
	if s.Status.Error != "" && (cmd == probeCmd || cmd.Parent() == subCmd) {
		_, _ = lipgloss.Fprintln(cmd.ErrOrStderr(), style.Yellow.Render("Warning: "+a.clean(s.Status.Error)))
	}
	return nil
}

func (a *app) readSnapshot(ctx context.Context, cmd *cobra.Command) (ipc.Snapshot, error) {
	if cmd == rootCmd || cmd == downCmd || cmd == statusCmd || cmd == subAddCmd ||
		cmd == upCmd && cmd.Flags().NArg() == 0 {
		return a.client.Current(ctx)
	}
	return a.client.Snapshot(ctx)
}

func (a *app) ensureDaemon(ctx context.Context, cmd *cobra.Command) (s ipc.Snapshot, err error) {
	dir, err := a.initClient()
	if err != nil {
		return s, err
	}
	ctx, cancel := context.WithTimeout(ctx, ipc.Wait)
	defer cancel()
	canStart := cmd != statusCmd && cmd != subListCmd && cmd != downCmd
	path := ipc.Socket(dir) + ".client.lock"
	for locked := false; ; {
		s, err = a.readSnapshot(ctx, cmd)
		if err == nil || ctx.Err() != nil || errors.Is(err, os.ErrPermission) {
			return s, err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			continue
		}
		replace := errors.Is(err, ipc.ErrVersion)
		start := replace || canStart && errors.Is(err, ipc.ErrNoDaemon)
		if locked {
			if !start {
				return s, err
			}
			return a.spawn(ctx, dir, cmd, replace)
		}
		if start {
			if err := ipc.EnsureDir(dir); err != nil {
				return s, fmt.Errorf("cannot create config directory: %w", err)
			}
		} else if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return s, err
		}
		// another client may be between shutdown and startup
		file, lockErr := lock.Acquire(path)
		if lockErr == nil {
			defer lock.Close(file)
			locked = true
			continue
		}
		if !errors.Is(lockErr, lock.ErrLocked) {
			return s, lockErr
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-time.After(ipc.Poll):
		}
	}
}

func (a *app) spawn(ctx context.Context, dir string, cmd *cobra.Command, replace bool) (s ipc.Snapshot, err error) {
	bin, err := justrayd()
	if err != nil {
		return s, err
	}
	if replace {
		if err := a.shutdown(ctx, dir); err != nil && !errors.Is(err, ipc.ErrNoDaemon) {
			return s, fmt.Errorf("cannot restart daemon: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return s, err
	}
	errLog, err := ipc.OpenLog(ipc.DaemonLog(dir))
	if err != nil {
		return s, err
	}
	defer lock.Close(errLog)

	daemon := exec.Command(bin)
	if cmd == upCmd || cmd == downCmd {
		daemon.Args = append(daemon.Args, "--no-restore")
	}
	daemon.Stderr = errLog
	detach.Cmd(daemon)
	if err := daemon.Start(); err != nil {
		return s, fmt.Errorf("cannot start daemon: %w", err)
	}
	exit := make(chan error, 1)
	go func() { exit <- daemon.Wait() }()
	for {
		s, err = a.readSnapshot(ctx, cmd)
		if err == nil || errors.Is(err, ipc.ErrVersion) || errors.Is(err, os.ErrPermission) {
			return s, err
		}
		select {
		case err := <-exit:
			if err != nil {
				return s, fmt.Errorf("cannot start daemon: %w (see %s)", err, errLog.Name())
			}
			if s, err = a.readSnapshot(ctx, cmd); err != nil {
				return s, fmt.Errorf("daemon exited before becoming ready: %w (see %s)", err, errLog.Name())
			}
			return s, nil
		case <-ctx.Done():
			return s, fmt.Errorf("waiting for daemon: %w", ctx.Err())
		case <-time.After(ipc.Poll):
		}
	}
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
