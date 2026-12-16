//go:build unix

package lock

import (
	"cmp"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

var ErrLocked = errors.New("daemon lock held")

func Open(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0o600)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	statErr := unix.Fstat(int(file.Fd()), &stat)
	if statErr == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG && stat.Nlink == 1 {
		return file, nil
	}
	Close(file)
	return nil, &os.PathError{Op: "open", Path: path, Err: cmp.Or(statErr, os.ErrInvalid)}
}

func File(path string) (func(), error) {
	file, err := Acquire(path)
	if err != nil {
		return nil, err
	}
	return func() { Close(file) }, nil
}

func Acquire(path string) (*os.File, error) {
	file, err := Open(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		Close(file)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return file, nil
}

func Close(file *os.File) { _ = file.Close() }
