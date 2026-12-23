package tui

import (
	"context"
	"image"
	"image/color"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/luynrs/justray/internal/client/tui/navigation"
	"github.com/luynrs/justray/internal/client/tui/settings"
	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/client/tui/tree"
	"github.com/luynrs/justray/internal/ipc"
)

const (
	topLines    = 2 // title + gap
	footerLines = 3 // status + help
)

type Model struct {
	client *ipc.Client

	snapshot ipc.Snapshot
	busy     bool
	terminal style.Terminal

	groups []tree.Group
	list   tree.List

	spin       spinner.Model
	cursor     int
	scroll     int
	navigation navigation.Keys

	editor       textarea.Model
	deleteTarget tree.Row
	dialog       *settings.Model
	saving       bool
	filter       textinput.Model
	help         viewport.Model
	activeModal  modalKind
	modalBounds  image.Rectangle
	modalBody    image.Rectangle
	dimmedColors map[color.Color]color.Color

	live       bool
	updates    chan pushed
	watch      context.Context
	cancel     context.CancelFunc
	starting   bool
	connecting bool
	importing  int
	start      func() error

	err     string
	errAt   time.Time
	focused time.Time

	w, h     int
	quitting bool
}

func New(c *ipc.Client, start func(context.Context) error) *Model {
	watch, cancel := context.WithCancel(context.Background())
	editor := textarea.New()
	editor.Prompt = ""
	editor.ShowLineNumbers = false
	editor.Placeholder = "Paste a subscription or node link..."
	editor.CharLimit = 4 << 20
	editor.KeyMap.InsertNewline.SetEnabled(false)
	editor.SetStyles(style.Editor)
	filter := textinput.New()
	filter.Prompt = "/"
	filter.CharLimit = 128
	filter.SetStyles(style.Input)
	terminal := style.DetectTTY("")
	m := &Model{
		client:       c,
		terminal:     terminal,
		spin:         spinner.New(spinner.WithSpinner(terminal.Spinner())),
		editor:       editor,
		filter:       filter,
		help:         viewport.New(),
		updates:      make(chan pushed),
		dimmedColors: make(map[color.Color]color.Color),
		watch:        watch,
		cancel:       cancel,
	}
	m.help.SoftWrap = true
	if start != nil {
		m.start = func() error { return start(watch) }
		m.starting = true
	}
	return m
}

func (m *Model) Init() tea.Cmd {
	var start tea.Cmd
	if m.starting {
		start = func() tea.Msg { return started{err: m.start()} }
	} else {
		start = watch(m.watch, m.client, m.updates)
	}
	var spin tea.Cmd
	if m.needsSpinner() {
		spin = m.spin.Tick
	}
	return tea.Batch(next(m.watch, m.updates), tickCmd(), start, spin)
}

func (m *Model) needsSpinner() bool {
	return m.connecting || m.starting || m.importing > 0 || m.live && m.busy
}

func (m *Model) syncTTY() {
	terminal := style.DetectTTY(m.snapshot.Settings.ForceTTY)
	if m.dialog != nil {
		terminal = m.dialog.Terminal()
	}
	if terminal == m.terminal {
		return
	}
	m.terminal = terminal
	m.spin = spinner.New(spinner.WithSpinner(terminal.Spinner()))
	if m.activeModal == modalHelp {
		m.resizeModal()
	}
}

func (m *Model) emoji() bool {
	return m.snapshot.Settings.Emoji == "on"
}

func (m *Model) editing() bool {
	return m.filter.Focused() || m.dialog != nil && m.dialog.Editing()
}

func (m *Model) data() tree.Data {
	return tree.Data{
		Collapsed: m.snapshot.Collapsed,
		Status:    m.snapshot.Status,
		Live:      m.live,
		Terminal:  m.terminal,
		Emoji:     m.emoji(),
		Spinner:   m.spin.View(),
		Details:   m.snapshot.Settings.Details,
	}
}

func (m *Model) visible() bool {
	pos := m.list.Position(m.cursor)
	return pos >= m.scroll && pos < m.scroll+m.height()
}

func (m *Model) connected() bool { return m.live && m.snapshot.Status.Connected }

func (m *Model) height() int { return max(m.h-topLines-footerLines, 1) }

func (m *Model) hasBody() bool { return m.h > topLines+footerLines }

func (m *Model) refilter() {
	m.list = m.data().List(m.groups, m.filter.Value())
	m.cursor, m.scroll = m.list.Clamp(m.cursor, m.scroll, m.height())
}

func (m *Model) quit() tea.Cmd {
	m.quitting = true
	m.cancel()
	return tea.Quit
}

func Run(c *ipc.Client, start func(context.Context) error) error {
	m := New(c, start)
	defer m.cancel()
	_, err := tea.NewProgram(m).Run()
	return err
}
