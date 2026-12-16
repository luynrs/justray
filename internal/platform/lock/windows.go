//go:build windows

package lock

import (
	"cmp"
	"os"

	"golang.org/x/sys/windows"
)

func Open(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	if err == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && info.NumberOfLinks == 1 {
		return file, nil
	}
	Close(file)
	return nil, &os.PathError{Op: "open", Path: path, Err: cmp.Or(err, os.ErrInvalid)}
}

func try(file *os.File) error {
	err := windows.LockFileEx(windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if err == windows.ERROR_LOCK_VIOLATION {
		return ErrLocked
	}
	return err
}
