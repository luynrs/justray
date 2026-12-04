package style

import (
	"cmp"
	"os"
	"strings"

	"charm.land/bubbles/v2/spinner"
)

type Terminal bool

func DetectTTY(force string) Terminal {
	if force == "on" {
		return true
	}
	term := strings.ToLower(os.Getenv("TERM"))
	if term == "linux" || term == "dumb" || strings.HasPrefix(term, "vt") || strings.HasPrefix(term, "cons") {
		return true
	}
	loc := strings.ToUpper(cmp.Or(os.Getenv("LC_ALL"), os.Getenv("LC_CTYPE"), os.Getenv("LANG")))
	return Terminal(loc == "C" || loc == "POSIX")
}

func (t Terminal) pick(tty, rich string) string {
	if t {
		return tty
	}
	return rich
}

func (t Terminal) Bar() string   { return t.pick("| ", "▎ ") }
func (t Terminal) Sep() string   { return t.pick("-", "·") }
func (t Terminal) Move() string  { return t.pick("j/k", "↑/↓") }
func (t Terminal) Fold() string  { return t.pick("h/l", "←/→") }
func (t Terminal) Enter() string { return t.pick("enter", "↵") }

func (t Terminal) Spinner() spinner.Spinner {
	if t {
		return spinner.Line
	}
	return spinner.MiniDot
}

func (t Terminal) Arrow(collapsed bool) string {
	if collapsed {
		return t.pick(">", "▶")
	}
	return t.pick("v", "▼")
}

func (t Terminal) Dot(filled bool) string {
	if filled {
		return t.pick("*", "●")
	}
	return t.pick("o", "○")
}

func (t Terminal) Check() string { return t.pick("+", "✓") }
func (t Terminal) Cross() string { return t.pick("x", "✗") }
