//go:build linux || darwin

package elevate

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"syscall"

	"github.com/luynrs/justray/internal/platform/lock"
)

func open(source, path string, uid int, mode os.FileMode) *os.File {
	helper, err := lock.Open(path, os.O_RDONLY)
	if err != nil {
		return nil
	}
	info, err := helper.Stat()
	if err == nil && info.Mode() == mode && int(info.Sys().(*syscall.Stat_t).Uid) == uid && matches(source, helper) {
		return helper
	}
	lock.Close(helper)
	return nil
}

func matches(source string, helper *os.File) bool {
	src, err := os.Open(source)
	if err != nil {
		return false
	}
	defer lock.Close(src)
	sourceHash, helperHash := sha256.New(), sha256.New()
	if _, err := io.Copy(sourceHash, src); err != nil {
		return false
	}
	_, err = io.Copy(helperHash, helper)
	return err == nil && bytes.Equal(sourceHash.Sum(nil), helperHash.Sum(nil))
}
