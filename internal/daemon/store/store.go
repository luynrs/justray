package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
)

type Subscription struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	URL       string         `json:"url"`
	Nodes     []domain.Node  `json:"nodes"`
	UpdatedAt time.Time      `json:"updated_at"`
	Traffic   domain.Traffic `json:"traffic,omitzero"`
	Warning   string         `json:"warning,omitempty"`
}

type State struct {
	Subscriptions []Subscription  `json:"subscriptions"`
	Active        domain.NodeRef  `json:"active,omitzero"`
	Last          domain.NodeRef  `json:"last,omitzero"`
	Tun           bool            `json:"tun,omitempty"`
	Pending       *Pending        `json:"pending,omitempty"`
	Settings      domain.Settings `json:"-"`
	Collapsed     []string        `json:"collapsed,omitempty"`
}

type Pending struct {
	Ref domain.NodeRef `json:"ref"`
	Tun bool           `json:"tun"`
}

// Disk reads and writes the daemon's persistent state.
type Disk struct{ Dir string }

func (d Disk) Load() (State, error) {
	var state State
	state.Settings.RefreshEvery = domain.DefaultRefresh
	if err := read(ipc.Config(d.Dir), &state.Settings); err != nil {
		return state, err
	}
	err := read(ipc.State(d.Dir), &state)
	if state.Subscriptions == nil {
		state.Subscriptions = []Subscription{}
	}
	return state, err
}

func read(path string, value any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func (d Disk) SaveState(state State) error {
	if state.Subscriptions == nil {
		state.Subscriptions = []Subscription{}
	}
	return write(ipc.State(d.Dir), state)
}

func (d Disk) SaveConfig(settings domain.Settings) error {
	settings.Autostart = ""
	for _, l := range []*[]string{&settings.Direct, &settings.Proxy, &settings.Block} {
		if *l == nil {
			*l = []string{}
		}
	}
	return write(ipc.Config(d.Dir), settings)
}

func write(path string, value any) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	encoder := json.NewEncoder(tmp)
	encoder.SetIndent("", "  ")
	if err = encoder.Encode(value); err == nil {
		err = ipc.Chown(name, tmp)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
		return err
	}
	if d, dirErr := os.Open(dir); dirErr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func NewID() string     { return newID(4) }
func NewNodeID() string { return newID(16) }

func newID(size int) string {
	var random [16]byte
	rand.Read(random[:size]) // documented never to fail
	return hex.EncodeToString(random[:size])
}
