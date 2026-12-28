package settings

import (
	"slices"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/luynrs/justray/internal/client/tui/navigation"
	"github.com/luynrs/justray/internal/client/tui/style"
	"github.com/luynrs/justray/internal/domain"
)

type Model struct {
	prev, next domain.Settings
	tabs       []tab
	tab        int
	cursor     int
	option     int
	scroll     int
	top        int
	width      int
	height     int
	navigation navigation.Keys
	input      textinput.Model
	cancel     bool
	err        string
}

func New(prev domain.Settings, top, width, height int) *Model {
	m := &Model{
		top: top, width: width, height: max(height, 1),
		prev: prev, next: prev.Clone(), input: textinput.New(),
	}
	m.input.Prompt = ""
	m.input.SetStyles(style.Input)
	style.ResizeInput(&m.input, width-8)
	m.tabs = tabs(&m.next)
	m.focus(0)
	return m
}

func (s *Model) Result() (prev, next domain.Settings, err error) {
	if s.cancel || !s.Changed() {
		return s.prev, s.prev, nil
	}
	next, err = s.next.Normalize()
	if err != nil {
		s.err = style.ErrorText(err)
	}
	return s.prev, next, err
}

func (s *Model) Terminal() style.Terminal { return style.DetectTTY(s.next.ForceTTY) }

func (s *Model) Changed() bool { return !s.prev.Equal(s.next) }

func (s *Model) Err() string { return s.err }

func (s *Model) Editing() bool { return s.input.Focused() }

func (s *Model) CancelNavigation() { s.navigation.Reset() }

func (s *Model) at() row { return s.bounds(s.cursor) }

func (s *Model) Update(msg tea.Msg) (closed bool, cmd tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		key := msg.String()
		if !s.Editing() {
			return s.key(key)
		}
		switch key {
		case "esc":
			s.err = ""
			s.input.Blur()
			return false, nil
		case "enter":
			s.submit(s.input.Value())
			return false, nil
		}
	case tea.MouseMsg:
		s.navigation.Reset()
		return false, s.mouse(msg)
	}
	if s.Editing() {
		s.input, cmd = s.input.Update(msg)
	}
	return false, cmd
}

func (s *Model) key(key string) (bool, tea.Cmd) {
	if motion, handled := s.navigation.Read(key); handled {
		s.navigate(motion)
		return false, nil
	}
	switch key {
	case "esc", "q":
		s.cancel = key == "q"
		return true, nil
	case "right", "l":
		s.step(1)
	case "left", "h":
		s.step(-1)
	case "tab":
		s.switchTab(1)
	case "shift+tab":
		s.switchTab(-1)
	case "enter":
		if len(s.at().enum) == 0 {
			return false, s.activate()
		}
		s.step(1)
	case "space":
		if s.at().options() > 0 {
			return false, s.activate()
		}
	case "d":
		if s.at().removable() {
			s.submit("")
		}
	}
	return false, nil
}

func (s *Model) mouse(msg tea.MouseMsg) tea.Cmd {
	mouse := msg.Mouse()
	if s.Editing() || mouse.X < 0 || mouse.X >= s.width {
		return nil
	}
	if click, ok := msg.(tea.MouseClickMsg); ok && click.Button == tea.MouseLeft && click.Y == 0 {
		if i, ok := s.tabAt(click.X); ok {
			s.switchTab(i - s.tab)
		}
		return nil
	}
	y := mouse.Y - s.top
	if y < 0 || y >= s.height {
		return nil
	}
	switch msg.(type) {
	case tea.MouseWheelMsg:
		switch mouse.Button {
		case tea.MouseWheelUp:
			s.scrollBy(-3)
		case tea.MouseWheelDown:
			s.scrollBy(3)
		}
	case tea.MouseClickMsg:
		if mouse.Button != tea.MouseLeft {
			return nil
		}
		position := s.scroll + y
		i := s.rowAt(position)
		r := s.bounds(i)
		if r.field == nil || position < r.start {
			return nil
		}
		if i != s.cursor {
			s.focus(i)
			s.reveal()
			return nil
		}
		if r.options() > 0 {
			if position == r.start {
				return nil
			}
			s.option = position - r.start - 1
		}
		return s.activate()
	}
	return nil
}

func (s *Model) submit(in string) {
	err := s.at().assign(in)
	s.err = style.ErrorText(err)
	if err == nil {
		s.input.Blur()
		s.reveal()
	}
}

func (s *Model) activate() tea.Cmd {
	s.reveal()
	s.err = ""
	r := s.at()
	switch {
	case len(r.multi) > 0:
		v := r.multi[s.option].value
		if *v == "on" {
			*v = "off"
		} else {
			*v = "on"
		}
	case len(r.enum) > 0:
		*r.text = r.enum[s.option]
	default:
		s.input.Placeholder = r.hint
		if r.removable() {
			s.input.Placeholder = "Delete?"
		} else if r.rules != nil {
			s.input.Placeholder = "domain, app, path, ip, src:, geoip: or geosite:"
		}
		s.input.SetValue(r.value())
		s.input.CursorEnd()
		cmd := s.input.Focus()
		s.clamp()
		return cmd
	}
	return nil
}

func (s *Model) step(delta int) {
	r := s.at()
	switch {
	case len(r.enum) > 0:
		s.option = (slices.Index(r.enum, *r.text) + delta + len(r.enum)) % len(r.enum)
		*r.text = r.enum[s.option]
		s.err = ""
	case len(r.multi) > 0:
		s.option = min(max(s.option+delta, 0), len(r.multi)-1)
	default:
		return
	}
	s.clamp()
}

func (s *Model) focus(cursor int) {
	s.cursor, s.option = cursor, 0
	if r := s.at(); len(r.enum) > 0 {
		s.option = max(slices.Index(r.enum, *r.text), 0)
	}
}

func (s *Model) navigate(motion navigation.Motion) {
	switch motion.Action {
	case 0:
		return
	case navigation.Reorder:
		if r := s.at(); r.removable() && domain.Reorder(*r.rules, r.index, motion.Direction) {
			s.err = ""
			s.focus(s.cursor + motion.Direction)
			s.reveal()
		}
	case navigation.Scroll:
		s.scrollBy(motion.Distance(s.height, s.contentHeight()))
	default:
		cursor, scroll := motion.Selection(s.cursor, s.count(), s.height, s.contentHeight(), func(i int) int {
			return s.bounds(i).start
		})
		if motion.Action != navigation.Move || cursor != s.cursor {
			s.focus(cursor)
		}
		s.scroll += scroll
		s.reveal()
	}
}

func (s *Model) switchTab(delta int) {
	s.tab = (s.tab + delta + len(s.tabs)) % len(s.tabs)
	s.scroll, s.err = 0, ""
	s.focus(0)
	s.reveal()
}
