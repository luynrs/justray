//go:build windows

package elevate

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func Needed(err error) bool {
	return errors.Is(err, os.ErrPermission) && !windows.GetCurrentProcessToken().IsElevated()
}

func Restart(_ *os.File, args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}

	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(self)
	params, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return err
	}
	if err := windows.ShellExecute(0, verb, file, params, nil, windows.SW_HIDE); err != nil {
		return fmt.Errorf("cannot grant permissions: %w", err)
	}
	return nil
}

func TakeReservation(string) (*os.File, error) { return nil, nil }
