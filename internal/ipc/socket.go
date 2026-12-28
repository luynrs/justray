package ipc

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/luynrs/justray/internal/platform/lock"
)

func Dir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "justray"), nil
}

func EnsureDir(dir string) error {
	for _, name := range []string{"logs", "ipc"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}

func Socket(dir string) string    { return filepath.Join(dir, "ipc", "justrayd.sock") }
func DaemonLog(dir string) string { return filepath.Join(dir, "logs", "daemon.log") }
func EngineLog(dir string) string { return filepath.Join(dir, "logs", "engine.log") }

func OpenLog(path string) (*os.File, error) {
	file, err := lock.Open(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return nil, err
	}
	if err := Chown(path, file); err != nil {
		lock.Close(file)
		return nil, err
	}
	return file, nil
}

func ClearLog(path string) error {
	file, err := lock.Open(path, os.O_WRONLY)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(file.Truncate(0), file.Close())
}

func owner() (int, int, bool) {
	if runtime.GOOS != "darwin" || os.Geteuid() != 0 {
		return 0, 0, false
	}
	uid, uidErr := strconv.Atoi(os.Getenv("JUSTRAY_UID"))
	gid, gidErr := strconv.Atoi(os.Getenv("JUSTRAY_GID"))
	if uidErr != nil || gidErr != nil || uid == 0 {
		return 0, 0, false
	}
	return uid, gid, true
}

func FileOwner() (int, int) {
	if uid, gid, ok := owner(); ok {
		return uid, gid
	}
	return os.Getuid(), os.Getgid()
}

func Chown(path string, file *os.File) error {
	uid, gid, ok := owner()
	if !ok {
		return nil
	}
	if file != nil {
		return file.Chown(uid, gid)
	}
	return os.Chown(path, uid, gid)
}
