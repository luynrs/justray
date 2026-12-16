package lock

import (
	"errors"
	"os"
)

var ErrLocked = errors.New("daemon lock held")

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
	if err := try(file); err != nil {
		Close(file)
		return nil, err
	}
	return file, nil
}

func Close(file *os.File) { _ = file.Close() }
