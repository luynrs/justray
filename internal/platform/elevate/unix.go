//go:build darwin || linux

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
	if err == nil && info.Mode() == mode && int(info.Sys().(*syscall.Stat_t).Uid) == uid {
		src, err := os.Open(source)
		if err == nil {
			defer lock.Close(src)
			sourceHash, helperHash := sha256.New(), sha256.New()
			_, sourceErr := io.Copy(sourceHash, src)
			_, helperErr := io.Copy(helperHash, helper)
			if sourceErr == nil && helperErr == nil && bytes.Equal(sourceHash.Sum(nil), helperHash.Sum(nil)) {
				return helper
			}
		}
	}
	lock.Close(helper)
	return nil
}
