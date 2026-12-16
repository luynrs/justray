//go:build windows

package lock

import (
	"cmp"
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

var ErrLocked = errors.New("daemon lock held")

func Open(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	statErr := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	if statErr == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && info.NumberOfLinks == 1 {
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
	if err := windows.LockFileEx(windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped)); err != nil {
		Close(file)
		if err == windows.ERROR_LOCK_VIOLATION {
			return nil, ErrLocked
		}
		return nil, err
	}
	return file, nil
}

func Close(file *os.File) { _ = file.Close() }
