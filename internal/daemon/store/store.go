package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/sagernet/bbolt"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
)

type Subscription struct {
	ID        string `json:"-"`
	Collapsed bool   `json:"-"`
	Name      string
	URL       string
	Nodes     []domain.Node
	UpdatedAt time.Time
	Traffic   domain.Traffic
	Warning   string
}

type Mode string

const Proxy, Tun Mode = "proxy", "tun"

type State struct {
	Session
	Settings      domain.Settings
	Subscriptions []Subscription
}

type Session struct {
	Selected  domain.NodeRef
	Connected bool
	Mode      Mode
}

type layout struct {
	Order     []string
	Collapsed []string
}

type DB struct {
	db         *bbolt.DB
	configPath string
}

const filename = "justray.db"

var stateBucket, subsBucket = []byte("state"), []byte("subscriptions")

func Open(dir string) (*DB, error) {
	path := filepath.Join(dir, filename)
	db, err := open(path, true)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	d := &DB{db: db, configPath: filepath.Join(dir, "config.json")}
	var empty bool
	err = db.View(func(tx *bbolt.Tx) error {
		key, _ := tx.Cursor().First()
		empty = key == nil
		return nil
	})
	if err == nil && empty {
		err = d.SaveSubscriptions(State{})
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, errors.Join(err, db.Close()))
	}
	return d, nil
}

func open(path string, create bool) (*bbolt.DB, error) {
	openFile := func(path string, flags int, _ os.FileMode) (*os.File, error) {
		f, err := lock.Open(path, flags&^os.O_CREATE)
		if create && errors.Is(err, os.ErrNotExist) {
			f, err = lock.Open(path, flags|os.O_EXCL)
			if err == nil {
				err = ipc.Chown(path, f)
			}
		} else if err == nil {
			var info os.FileInfo
			if info, err = f.Stat(); err == nil && info.Size() == 0 {
				err = errors.New("empty database file")
			} else if err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				err = f.Chmod(0o600)
			}
		}
		if f != nil && err != nil {
			return nil, errors.Join(err, f.Close())
		}
		return f, err
	}
	return bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second, OpenFile: openFile})
}

// offline disconnect, no config or profile creation
func Disconnect(dir string) (bool, error) {
	db, err := open(filepath.Join(dir, filename), false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s Session
	err = db.View(s.loadSession)
	changed := err == nil && s.Connected
	if changed {
		s.Connected = false
		err = db.Update(s.saveSession)
	}
	return changed, errors.Join(err, db.Close())
}

func (d *DB) Close() error { return d.db.Close() }

func (d *DB) Load() (s State, err error) {
	err = d.db.View(func(tx *bbolt.Tx) error {
		if err := s.loadSession(tx); err != nil {
			return err
		}
		subs := tx.Bucket(subsBucket)
		if subs == nil {
			return errors.New("missing subscriptions")
		}
		var view layout
		if err := get(tx.Bucket(stateBucket), "layout", &view); err != nil {
			return err
		}
		if len(view.Order) != subs.Stats().KeyN {
			return errors.New("layout does not match stored subscriptions")
		}
		s.Subscriptions = make([]Subscription, len(view.Order))
		byID := make(map[string]*Subscription, len(view.Order))
		for i, id := range view.Order {
			sub := &s.Subscriptions[i]
			if id == "" || byID[id] != nil {
				return errors.New("missing or duplicate subscription ID")
			}
			sub.ID, byID[id] = id, sub
			if err := get(subs, id, sub); err != nil {
				return err
			}
		}
		for _, id := range view.Collapsed {
			sub := byID[id]
			if sub == nil || sub.Collapsed {
				return errors.New("unknown or duplicate collapsed subscription ID")
			}
			sub.Collapsed = true
		}
		return nil
	})
	if err != nil {
		return State{}, fmt.Errorf("load %s: %w", filename, err)
	}
	s.Settings, err = d.loadConfig()
	if err != nil {
		return State{}, fmt.Errorf("load config.json: %w", err)
	}
	return s, nil
}

func (d *DB) SaveSession(s Session) error {
	return d.db.Update(s.saveSession)
}

func (s *Session) loadSession(tx *bbolt.Tx) error {
	state := tx.Bucket(stateBucket)
	if state == nil {
		return errors.New("missing state")
	}
	if err := get(state, "session", s); err != nil {
		return err
	}
	if s.Mode != Proxy && s.Mode != Tun {
		return fmt.Errorf("unknown connection mode %q", s.Mode)
	}
	return nil
}

func (s Session) saveSession(tx *bbolt.Tx) error {
	if s.Mode == "" {
		s.Mode = Proxy
	}
	state, err := tx.CreateBucketIfNotExists(stateBucket)
	if err != nil {
		return err
	}
	return put(state, "session", s)
}

// only rewrite changed subscriptions
func (d *DB) SaveSubscriptions(s State, changedIDs ...string) error {
	return d.db.Update(func(tx *bbolt.Tx) error {
		if err := s.saveSession(tx); err != nil {
			return err
		}
		subs, err := tx.CreateBucketIfNotExists(subsBucket)
		if err != nil {
			return err
		}
		view := layoutOf(s.Subscriptions)
		for _, id := range changedIDs {
			if i := slices.Index(view.Order, id); i >= 0 {
				err = put(subs, id, &s.Subscriptions[i])
			} else {
				err = subs.Delete([]byte(id))
			}
			if err != nil {
				return err
			}
		}
		return put(tx.Bucket(stateBucket), "layout", view)
	})
}

func (d *DB) SaveLayout(subs []Subscription) error {
	return d.db.Update(func(tx *bbolt.Tx) error {
		return put(tx.Bucket(stateBucket), "layout", layoutOf(subs))
	})
}

func layoutOf(subs []Subscription) layout {
	view := layout{Order: make([]string, len(subs)), Collapsed: []string{}}
	for i, sub := range subs {
		view.Order[i] = sub.ID
		if sub.Collapsed {
			view.Collapsed = append(view.Collapsed, sub.ID)
		}
	}
	return view
}

func put(b *bbolt.Bucket, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	return b.Put([]byte(name), data)
}

func get(b *bbolt.Bucket, name string, value any) error {
	data := bytes.TrimSpace(b.Get([]byte(name)))
	if len(data) == 0 || data[0] != '{' {
		return fmt.Errorf("missing or invalid record: %s", name)
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	return nil
}

func (d *DB) loadConfig() (domain.Settings, error) {
	settings := &domain.Settings{General: domain.General{RefreshEvery: domain.DefaultRefresh}}
	f, err := lock.Open(d.configPath, os.O_RDONLY)
	create := errors.Is(err, os.ErrNotExist)
	if err == nil {
		defer lock.Close(f)
		dec := json.NewDecoder(f)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&settings); err != nil {
			return domain.Settings{}, err
		}
		if settings == nil || dec.Decode(new(any)) != io.EOF {
			return domain.Settings{}, errors.New("expected a single settings object")
		}
	} else if !create {
		return domain.Settings{}, err
	}
	settings.Autostart = ""
	config, err := settings.Normalize()
	if create && err == nil {
		err = d.SaveConfig(config)
	}
	return config, err
}

func (d *DB) SaveConfig(settings domain.Settings) error {
	settings.Autostart = "" // managed by the os
	dir := filepath.Dir(d.configPath)
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	err = errors.Join(enc.Encode(settings), ipc.Chown(f.Name(), f), f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), d.configPath)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	// best effort after rename
	if parent, err := os.Open(dir); err == nil {
		_ = parent.Sync()
		lock.Close(parent)
	}
	return nil
}
