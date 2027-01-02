package cli

import (
	"os"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

func out(s string) { _, _ = lipgloss.Println(s) }

func (a *app) done(text string) { out(style.Green.Bold(true).Render(a.terminal.Check()) + " " + text) }

func (a *app) warn(text string) {
	if text != "" {
		out(style.Yellow.Render("Warning: " + a.clean(text)))
	}
}

func fields(pairs ...[2]string) {
	out(fieldsText(pairs...))
}

func fieldsText(pairs ...[2]string) string {
	w := 0
	for _, p := range pairs {
		w = max(w, lipgloss.Width(p[0]))
	}
	lines := make([]string, len(pairs))
	for i, p := range pairs {
		lines[i] = "  " + style.Pad(style.Gray.Render(p[0]+":"), w+1) + " " + p[1]
	}
	return strings.Join(lines, "\n")
}

func (a *app) report(s ipc.Snapshot) {
	st := s.Status
	if !st.Connected {
		out(style.Gray.Render(a.terminal.Dot(false)) + " Disconnected")
		if n := lookup(s.Selected, s.Nodes); n.NodeID != "" {
			fields(append([][2]string{{"Last node", a.name(n.Name, n.NodeID)}}, a.nodeFields(n)...)...)
		}
		return
	}
	text := "Connected via " + strings.ToUpper(modeWord(st.Tun))
	if uptime := st.Uptime(); uptime > 0 {
		text += " for " + style.Uptime(uptime)
	}
	a.done(text)
	n := lookup(st.NodeRef, s.Nodes)
	pairs := [][2]string{{"Node", a.name(st.NodeName, st.NodeRef.NodeID)}}
	if !st.Tun && st.Port > 0 {
		pairs = append(pairs, [2]string{"Proxy", domain.ServerAddress("127.0.0.1", st.Port)})
	}
	fields(append(pairs, a.nodeFields(n)...)...)
}

func lookup(ref domain.NodeRef, nodes []ipc.Node) ipc.Node {
	for _, n := range nodes {
		if n.NodeID == ref.NodeID && (ref.SubscriptionID == "" || n.SubscriptionID == ref.SubscriptionID) {
			return n
		}
	}
	return ipc.Node{}
}

func (a *app) nodeFields(n ipc.Node) [][2]string {
	if n.Server == "" {
		return nil
	}
	return [][2]string{
		{"Server", domain.ServerAddress(a.clean(n.Server), n.Port)},
		{"Protocol", n.Protocol},
	}
}

func latency(n ipc.Node) string {
	if !n.Probed {
		return style.Gray.Render("not tested")
	}
	if n.Alive {
		return style.Latency(n.Duration).Render(n.Latency())
	}
	return style.Red.Render(n.Latency())
}

func (a *app) name(name, id string) string {
	if id == "" {
		return a.clean(name)
	}
	return a.clean(name) + " " + style.Gray.Render("("+shortID(id)+")")
}

func shortID(id string) string { return id[:min(8, len(id))] }

func modeWord(tun bool) string {
	if tun {
		return "tun"
	}
	return "proxy"
}

func (a *app) fail(err error) {
	if msg := style.ErrorText(err); msg != "" {
		_, _ = lipgloss.Fprintln(os.Stderr, style.Red.Bold(true).Render(a.terminal.Cross()), a.clean(msg))
	}
}

func (a *app) clean(s string) string { return a.terminal.Sanitize(s, a.emoji) }

func (a *app) configureOutput(s domain.Settings) {
	a.emoji = s.Emoji == "on"
	a.terminal = style.DetectTTY(s.ForceTTY)
}

func (a *app) spin(text string) func() {
	if fi, err := os.Stdout.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return func() {}
	}
	s := a.terminal.Spinner()
	quit, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			_, _ = lipgloss.Printf("\r%s %s", style.Yellow.Render(s.Frames[i%len(s.Frames)]), text)
			select {
			case <-quit:
				return
			case <-time.After(s.FPS):
			}
		}
	}()
	return func() {
		close(quit)
		<-stopped
		_, _ = lipgloss.Print("\r\x1b[K")
	}
}
