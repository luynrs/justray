package device

import (
	"runtime"

	"github.com/luynrs/justray/internal/version"
)

func UserAgent() string {
	return "JustRay/" + version.Version + "/" + OSName()
}

func OSName() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	case "darwin":
		return "macOS"
	default:
		return runtime.GOOS
	}
}
