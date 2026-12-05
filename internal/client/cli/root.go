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
	"strings"
	"syscall"
	"time"
	"unicode"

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
	emoji    bool
	terminal style.Terminal
}

const cmdGroup = "commands"

var rootCmd = &cobra.Command{
	Use:     "justray <command>",
	Long:    `A modern VPN client that lives in your terminal`,
	Version: version.String(),

	SilenceErrors: true,
	SilenceUsage:  true,
}

func cmdLine(c *cobra.Command) string {
	return fmt.Sprintf("%-*s", c.NamePadding()+1, c.Name()+":")
}

const usageTemplate = `{{bold "USAGE"}}
  {{.UseLine}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

{{bold "AVAILABLE COMMANDS"}}{{range $cmds}}{{if .IsAvailableCommand}}
  {{cmdLine .}} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{bold .Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) .IsAvailableCommand)}}
  {{cmdLine .}} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

{{bold "ADDITIONAL COMMANDS"}}{{range $cmds}}{{if (and (eq .GroupID "") .IsAvailableCommand)}}
  {{cmdLine .}} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

{{bold "FLAGS"}}
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

{{bold "GLOBAL FLAGS"}}
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} <command> --help" for more information about a command.{{end}}
`

func init() {
	cobra.MousetrapHelpText = "" // allow launch tui directly
	cobra.EnableCommandSorting = false
	cobra.AddTemplateFunc("bold", style.Bold.Render)
	cobra.AddTemplateFunc("cmdLine", cmdLine)
	cobra.AddTemplateFunc("versionBlock", versionBlock)
	rootCmd.SetUsageTemplate(usageTemplate)
	rootCmd.SetVersionTemplate("{{versionBlock}}")
	rootCmd.AddGroup(&cobra.Group{ID: cmdGroup, Title: "AVAILABLE COMMANDS"})
	rootCmd.AddCommand(upCmd, downCmd, stopCmd, probeCmd, statusCmd, subCmd, logsCmd, versionCmd)
}

func Execute() int {
	a := &app{terminal: style.DetectTTY("")}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rootCmd.Use = filepath.Base(os.Args[0]) + " <command>"
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		tun, _ := cmd.Flags().GetBool("tun")
		proxy, _ := cmd.Flags().GetBool("proxy")
		if tun && proxy {
			return errors.New("cannot use both --tun and --proxy")
		}
		for c := cmd; c != nil; c = c.Parent() {
			if c.Name() == cobra.ShellCompRequestCmd || c.Name() == "completion" || c.Name() == "help" || c.Name() == "stop" || c.Name() == "version" || c.Name() == "logs" {
				return nil
			}
		}
		switch cmd {
		case rootCmd:
			_, err := a.initClient()
			return err
		case statusCmd, subListCmd, downCmd:
			return a.connect(cmd.Context(), false)
		default:
			return a.start(cmd.Context())
		}
	}
	rootCmd.RunE = func(cmd *cobra.Command, args []string) error {
		return tui.Run(a.client, a.start)
	}
	upCmd.RunE = a.up
	downCmd.RunE = a.down
	stopCmd.RunE = a.stop
	probeCmd.RunE = a.probe
	statusCmd.RunE = a.status
	subAddCmd.RunE = a.add
	subRemoveCmd.RunE = a.remove
	subRefreshCmd.RunE = a.refresh
	subListCmd.RunE = a.list
	logsCmd.RunE = logs
	upCmd.ValidArgsFunction = a.complete
	subRemoveCmd.ValidArgsFunction = a.complete
	subRefreshCmd.ValidArgsFunction = a.complete
	probeCmd.ValidArgsFunction = a.complete

	rootCmd.SetOut(lipgloss.Writer)
	rootCmd.InitDefaultVersionFlag()
	rootCmd.Flags().Lookup("version").Usage = "Show version"
	rootCmd.InitDefaultCompletionCmd()
	for _, c := range rootCmd.Commands() {
		if c.Name() == "completion" {
			c.Short = "Generate shell completion scripts"
		}
	}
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
	c.Flags().Lookup("help").Usage = "Show help for command"
	for _, sub := range c.Commands() {
		help(sub)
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

func (a *app) start(ctx context.Context) error {
	return a.connect(ctx, true)
}

func (a *app) connect(ctx context.Context, launch bool) error {
	dir, err := a.initClient()
	if err != nil {
		return err
	}
	if !launch {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return ctx.Err()
		}
	} else if err := ipc.EnsureDir(dir); err != nil {
		return fmt.Errorf("cannot create config directory: %w", err)
	}
	socket := ipc.Socket(dir)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
		if !errors.Is(err, lock.ErrLocked) {
			return err
		}
		if err := a.client.Ping(ctx); err == nil || errors.Is(err, os.ErrPermission) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(ipc.Retry):
		}
	}
	pingErr := a.client.Ping(ctx)
	replacing := errors.Is(pingErr, ipc.ErrVersion)
	switch {
	case pingErr == nil:
		return nil
	case errors.Is(pingErr, context.DeadlineExceeded):
		_, err := waitSnapshot(ctx, a.client)
		return err
	case !launch && errors.Is(pingErr, ipc.ErrNoDaemon):
		return nil
	case !launch || !replacing && !errors.Is(pingErr, ipc.ErrNoDaemon):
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
		if err := waitStopped(stopCtx, socket, ipc.Stop); err != nil {
			return fmt.Errorf("cannot restart daemon: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := spawn(bin, dir); err != nil {
		return fmt.Errorf("cannot start daemon: %w", err)
	}
	snapshot, err := waitSnapshot(ctx, a.client)
	if err == nil && snapshot.Status.Error != "" {
		err = errors.New(snapshot.Status.Error)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("cannot start daemon: %w", err)
	}
	return err
}

func spawn(bin, dir string) error {
	errLog, err := os.OpenFile(ipc.DaemonLog(dir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = errLog.Close() }()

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
	if bin := sibling("justrayd"); bin != "" {
		return bin, nil
	}
	if path, err := exec.LookPath(exeName("justrayd")); err == nil {
		return path, nil
	}
	return "", errors.New("justrayd not found")
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func sibling(name string) string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	path := filepath.Join(filepath.Dir(self), exeName(name))
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

func waitSnapshot(ctx context.Context, c *ipc.Client) (ipc.Snapshot, error) {
	for {
		snapshot, err := c.Snapshot(ctx)
		if err == nil || errors.Is(err, ipc.ErrVersion) || errors.Is(err, os.ErrPermission) {
			return snapshot, err
		}
		select {
		case <-ctx.Done():
			return ipc.Snapshot{}, ctx.Err()
		case <-time.After(ipc.Retry):
		}
	}
}

var errNotFound = errors.New("not found")

func match[T any](terminal style.Terminal, key, noun string, items []T, idName func(T) (id, name string), regex ...bool) (T, error) {
	var zero T
	if key == "" && (len(regex) == 0 || !regex[0]) {
		return zero, fmt.Errorf("%s %w: %s", noun, errNotFound, key)
	}
	var re *regexp.Regexp
	if len(regex) > 0 && regex[0] {
		pattern := key
		if !strings.ContainsFunc(pattern, unicode.IsUpper) {
			pattern = "(?i)" + pattern
		}
		var err error
		if re, err = regexp.Compile(pattern); err != nil {
			return zero, fmt.Errorf("invalid %s regex: %w", noun, err)
		}
	}

	keyLower := strings.ToLower(key)
	var hits, exact []T
	var names []string
	for _, it := range items {
		id, name := idName(it)
		clean := terminal.Sanitize(name, true)
		var matched bool
		if re != nil {
			matched = re.MatchString(clean)
		} else {
			idLower := strings.ToLower(id)
			if idLower == keyLower {
				return it, nil
			}
			if strings.EqualFold(name, key) {
				exact = append(exact, it)
			}
			matched = strings.HasPrefix(idLower, keyLower) || strings.Contains(strings.ToLower(name), keyLower)
		}
		if matched {
			hits = append(hits, it)
			names = append(names, fmt.Sprintf("%s (%s)", clean, shortID(id)))
		}
	}
	if len(hits) > 1 && len(exact) == 1 {
		return exact[0], nil
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return zero, fmt.Errorf("%s %w: %s", noun, errNotFound, key)
	default:
		return zero, fmt.Errorf("ambiguous %s: %s (%s)", noun, key, strings.Join(names, ", "))
	}
}

func (a *app) complete(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if _, err := a.initClient(); err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), time.Second)
	defer cancel()
	snapshot, err := a.client.Snapshot(ctx)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names := make([]string, 0, len(snapshot.Subscriptions)+len(snapshot.Nodes))
	direct := make(map[string]bool)
	for _, sub := range snapshot.Subscriptions {
		if cmd != upCmd && (cmd != subRefreshCmd || sub.Refreshable) {
			names = append(names, sub.Name)
		}
		if cmd == subRemoveCmd && !sub.Refreshable {
			direct[sub.SubscriptionID] = true
		}
	}
	for _, node := range snapshot.Nodes {
		if cmd == upCmd || cmd == probeCmd || cmd == subRemoveCmd && direct[node.SubscriptionID] {
			names = append(names, node.Name)
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
