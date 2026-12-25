package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sagernet/bbolt"
	berrors "github.com/sagernet/bbolt/errors"

	"github.com/luynrs/justray/internal/domain"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func verify(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func openDB(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}

func load(t *testing.T, db *DB) State {
	t.Helper()
	s, err := db.Load()
	must(t, err)
	return s
}

func seed(t *testing.T, db *DB, s State) {
	t.Helper()
	ids := make([]string, len(s.Subscriptions))
	for i, sub := range s.Subscriptions {
		ids[i] = sub.ID
	}
	must(t, db.SaveSubscriptions(s, ids...))
}

func testState() State {
	return State{Subscriptions: []Subscription{
		{ID: "a", Nodes: []domain.Node{{ID: "first"}}},
		{ID: "b", Nodes: []domain.Node{{ID: "second"}}},
	}}
}

func TestRoundtrip(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	s := load(t, db)
	verify(t, len(s.Subscriptions) == 0 && s.Settings.RefreshEvery == domain.DefaultRefresh && s.Mode == Proxy, "initial state: %+v", s)
	s.Settings.RefreshEvery = 0
	s.Settings.Autostart = "on"
	s.Settings.Direct = []string{"example.org"}
	normalized, err := s.Settings.Normalize()
	must(t, err)
	s.Settings = normalized
	s.Subscriptions = []Subscription{
		{
			ID: "z", Name: "test", URL: "https://example.com/sub?a=1&b=2", Warning: "partial",
			UpdatedAt: time.Now().UTC(),
			Traffic:   domain.Traffic{UploadBytes: 1, DownloadBytes: 2, TotalBytes: 3},
			Nodes: []domain.Node{{
				ID: "n1", Name: "node", Protocol: domain.VLESS,
				Server: "1.2.3.4", Port: 443, Auth: domain.Auth{UUID: "uuid"},
				TLS: &domain.TLS{SNI: "example.com", ALPN: []string{"h2"}},
			}},
		},
		{ID: "a", Nodes: []domain.Node{
			{ID: "n2", Native: []json.RawMessage{json.RawMessage(`{"type":"http","tag":"one"}`)}},
			{ID: "n3", WireGuard: json.RawMessage(`{"mtu":1280}`)},
		}},
	}
	s.Selected = domain.NodeRef{SubscriptionID: "z", NodeID: "n1"}
	s.Connected, s.Mode = true, Tun
	s.Subscriptions[1].Collapsed = true
	must(t, db.SaveConfig(s.Settings))
	seed(t, db, s)
	must(t, db.Close())
	s.Settings.Autostart = ""
	got := load(t, openDB(t, dir))
	verify(t, reflect.DeepEqual(got, s), "loaded %+v, want %+v", got, s)
}

func TestUnknownMode(t *testing.T) {
	db := openDB(t, t.TempDir())
	must(t, db.SaveSession(Session{Mode: "unknown"}))
	_, err := db.Load()
	verify(t, err != nil, "loaded an unknown mode")
}

func TestDisconnect(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	s := testState()
	s.Connected, s.Mode = true, Tun
	s.Selected = domain.NodeRef{SubscriptionID: s.Subscriptions[0].ID, NodeID: s.Subscriptions[0].Nodes[0].ID}
	seed(t, db, s)
	must(t, db.Close())
	changed, err := Disconnect(dir)
	must(t, err)
	verify(t, changed, "first disconnect reported unchanged")
	changed, err = Disconnect(dir)
	must(t, err)
	verify(t, !changed, "second disconnect reported changed")
	_, err = os.Stat(db.configPath)
	verify(t, os.IsNotExist(err), "disconnect created config.json")
	s.Connected = false
	got := load(t, openDB(t, dir))
	verify(t, got.Session == s.Session && reflect.DeepEqual(got.Subscriptions, s.Subscriptions), "disconnect changed the selection, mode or subscriptions")
}

func TestSaveChanges(t *testing.T) {
	db := openDB(t, t.TempDir())
	s := testState()
	seed(t, db, s)
	s.Subscriptions[0].Nodes[0].WireGuard = json.RawMessage("{")
	s.Subscriptions[1].Name = "updated"
	must(t, db.SaveSubscriptions(s, "b"))
	slices.Reverse(s.Subscriptions)
	s.Subscriptions[0].Name = "unsaved"
	s.Subscriptions[1].Collapsed = true
	must(t, db.SaveLayout(s.Subscriptions))
	must(t, db.SaveSession(Session{Mode: Tun}))
	got := load(t, db)
	verify(t, got.Mode == Tun && got.Subscriptions[0].ID == "b" && got.Subscriptions[0].Name == "updated" && got.Subscriptions[1].Collapsed, "independent writes: %+v", got)
	got.Subscriptions = got.Subscriptions[:1]
	must(t, db.SaveSubscriptions(got, "a"))
	saved := load(t, db)
	verify(t, reflect.DeepEqual(saved, got), "remove changed unrelated records: %+v", saved)
}

func TestFailedWriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	s := testState()
	seed(t, db, s)
	prev := load(t, db)
	s.Mode = Tun
	s.Subscriptions[0].Nodes[0].Name = "changed"
	s.Subscriptions[1].Nodes[0].WireGuard = json.RawMessage("{")
	err := db.SaveSubscriptions(s, "a", "b")
	verify(t, err != nil, "accepted invalid node data")
	must(t, db.Close())
	got := load(t, openDB(t, dir))
	verify(t, reflect.DeepEqual(got, prev), "partial transaction: %+v", got)
}

func TestSubscriptionIDs(t *testing.T) {
	db := openDB(t, t.TempDir())
	seed(t, db, testState())
	reject := func(invalid layout) {
		t.Helper()
		must(t, db.db.Update(func(tx *bbolt.Tx) error {
			return put(tx.Bucket(stateBucket), "layout", invalid)
		}))
		_, err := db.Load()
		verify(t, err != nil, "loaded invalid layout: %+v", invalid)
	}
	reject(layout{Order: []string{"a"}})
	reject(layout{Order: []string{"", "b"}})
	reject(layout{Order: []string{"a", "a"}})
	reject(layout{Order: []string{"a", "missing"}})
	reject(layout{Order: []string{"a", "b"}, Collapsed: []string{"unknown"}})
	reject(layout{Order: []string{"a", "b"}, Collapsed: []string{"a", "a"}})
}

func TestCorruptRecord(t *testing.T) {
	db := openDB(t, t.TempDir())
	seed(t, db, testState())
	reject := func(invalid string) {
		t.Helper()
		must(t, db.db.Update(func(tx *bbolt.Tx) error {
			return tx.Bucket(subsBucket).Put([]byte("a"), []byte(invalid))
		}))
		_, err := db.Load()
		verify(t, err != nil, "loaded corrupt subscription: %s", invalid)
	}
	reject("null")
	reject("{")
	seed(t, db, testState())
	must(t, db.db.Update(func(tx *bbolt.Tx) error {
		return tx.DeleteBucket(stateBucket)
	}))
	_, err := db.Load()
	verify(t, err != nil, "lost index was treated as a fresh database")
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filename)
	_, err := Open(filepath.Join(dir, "missing"))
	verify(t, errors.Is(err, os.ErrNotExist), "missing directory: %v", err)
	reject := func(data string) {
		t.Helper()
		must(t, os.WriteFile(path, []byte(data), 0o600))
		db, err := Open(dir)
		if err == nil {
			must(t, db.Close())
			t.Fatalf("opened corrupt database %q", data)
		}
		got, err := os.ReadFile(path)
		must(t, err)
		verify(t, string(got) == data, "corrupt database %q was overwritten", data)
	}
	reject("")
	reject("damaged database")
}

func TestDatabaseFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unix permissions and symlinks")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, filename)
	check := func() {
		t.Helper()
		must(t, openDB(t, dir).Close())
		info, err := os.Stat(path)
		must(t, err)
		verify(t, info.Mode().Perm() == 0o600, "database permissions: %v", info.Mode())
	}
	check()
	must(t, os.Chmod(path, 0o644))
	check()
	target := filepath.Join(dir, "target")
	must(t, os.Rename(path, target))
	must(t, os.Symlink(target, path))
	db, err := Open(dir)
	if err == nil {
		must(t, db.Close())
		t.Fatal("followed a database symlink")
	}
}

func TestExclusiveOpen(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	other, err := Open(dir)
	if err == nil {
		must(t, other.Close())
		t.Fatal("opened two writers")
	}
	verify(t, errors.Is(err, berrors.ErrTimeout), "unexpected lock error: %v", err)
	must(t, db.Close())
	openDB(t, dir)
}

func TestManualConfig(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	const config = `{"connection":{"port":1234}}`
	must(t, os.WriteFile(db.configPath, []byte(config), 0o600))
	s := load(t, db)
	verify(t, len(s.Subscriptions) == 0 && s.Settings.RefreshEvery == domain.DefaultRefresh && s.Settings.Port == 1234, "unexpected initial state: %+v", s)
	seed(t, db, testState())
	got, err := os.ReadFile(db.configPath)
	must(t, err)
	verify(t, string(got) == config, "modified %s", db.configPath)
	reject := func(invalid string) {
		t.Helper()
		must(t, os.WriteFile(db.configPath, []byte(invalid), 0o600))
		_, err := db.Load()
		verify(t, err != nil, "accepted %q", invalid)
		got, err := os.ReadFile(db.configPath)
		must(t, err)
		verify(t, string(got) == invalid, "overwrote invalid config %q", invalid)
	}
	reject("")
	reject("null")
	reject("{}{}")
	reject(`{"typo":1}`)
	reject(`{"connection":{"port":-1}}`)
}
