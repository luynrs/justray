//go:build darwin || linux

package elevate

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
)

const (
	self         = "/proc/self/exe"
	elevatedDir  = "/var/lib/justray/elevated"
	darwinHelper = "/Library/PrivilegedHelperTools/justrayd"
	netAdminCap  = 1 << 12 // CAP_NET_ADMIN
)

func Needed(err error) bool {
	if !errors.Is(err, os.ErrPermission) {
		return false
	}
	if runtime.GOOS == "darwin" {
		return os.Geteuid() != 0
	}
	data, readErr := os.ReadFile("/proc/self/status")
	if readErr != nil {
		return true
	}
	for line := range strings.Lines(string(data)) {
		value, ok := strings.CutPrefix(line, "CapEff:")
		if !ok {
			continue
		}
		mask, parseErr := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		return parseErr != nil || mask&netAdminCap == 0
	}
	return true
}

func Restart(reservation *os.File, args ...string) error {
	if runtime.GOOS == "darwin" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		command := "HOME=" + quote(home) + " JUSTRAY_UID=" + strconv.Itoa(os.Getuid()) + " JUSTRAY_GID=" + strconv.Itoa(os.Getgid()) +
			" JUSTRAY_DAEMON_PATH=" + quote(exe) + " " + quote(darwinHelper)
		for _, arg := range args {
			command += " " + quote(arg)
		}
		command += " </dev/null >/dev/null 2>&1 &"
		if cached := open(exe, darwinHelper, 0, 0o755); cached != nil {
			lock.Close(cached)
		} else {
			command = "/usr/bin/install -d -o root -g wheel -m 0755 /Library/PrivilegedHelperTools && " +
				"/usr/bin/install -o root -g wheel -m 0755 " + quote(exe) + " " + darwinHelper +
				" && { " + command + " }"
		}
		script := `do shell script "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(command) + `" with administrator privileges`
		ctx, cancel := context.WithTimeout(context.Background(), ipc.Timeout-time.Second)
		defer cancel()
		process := exec.CommandContext(ctx, "osascript", "-e", script)
		process.WaitDelay = time.Second
		if output, err := process.CombinedOutput(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("cannot start helper: %w: %s", err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	if hasNetAdmin(self) {
		return errors.New("CAP_NET_ADMIN is not effective for this process")
	}
	uid := os.Getuid()
	user := strconv.Itoa(uid)
	path := elevatedDir + "/justrayd-" + user
	for attempt := range 2 {
		if attempt == 1 {
			source, err := os.Open(self)
			if err != nil {
				return err
			}
			defer lock.Close(source)
			program := "pkexec"
			if _, err := exec.LookPath(program); err != nil {
				program = "sudo"
			}
			ctx, cancel := context.WithTimeout(context.Background(), ipc.Timeout)
			defer cancel()
			command := exec.CommandContext(ctx, program, "/bin/sh", "-c", `set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
dir=$1
uid=$2
install -d -m 0755 -o root -g root "$dir"
stage=$(mktemp -d "$dir/.install.XXXXXXXX")
trap 'rm -f "$stage/justrayd"; rmdir "$stage"' EXIT
cat >"$stage/justrayd"
chmod 0500 "$stage/justrayd"
chown "$uid" "$stage/justrayd"
setcap cap_net_admin+ep "$stage/justrayd"
mv -fT "$stage/justrayd" "$dir/justrayd-$uid"`, "justrayd", elevatedDir, user)
			command.Stdin = source
			if err := command.Run(); err != nil {
				return fmt.Errorf("cannot grant permissions: %w", cmp.Or(ctx.Err(), err))
			}
		}
		helper := open(self, path, uid, 0o500)
		if helper == nil {
			continue
		}
		executable := fmt.Sprintf("/proc/self/fd/%d", helper.Fd())
		if hasNetAdmin(executable) {
			defer lock.Close(helper)
			syscall.ForkLock.RLock()
			defer syscall.ForkLock.RUnlock()
			fd := reservation.Fd()
			if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
				return err
			}
			defer unix.CloseOnExec(int(fd))
			env := append(os.Environ(), "JUSTRAY_ELEVATION_FD="+strconv.Itoa(int(fd)))
			return syscall.Exec(executable, append([]string{os.Args[0]}, args...), env)
		}
		lock.Close(helper)
	}
	return errors.New("cannot verify elevated daemon")
}

func TakeReservation(path string) (*os.File, error) {
	if runtime.GOOS == "darwin" {
		return nil, nil
	}
	raw := os.Getenv("JUSTRAY_ELEVATION_FD")
	_ = os.Unsetenv("JUSTRAY_ELEVATION_FD")
	if raw == "" {
		return nil, nil
	}
	descriptor, err := strconv.Atoi(raw)
	if err != nil || descriptor < 3 {
		return nil, errors.New("invalid inherited elevation lock descriptor")
	}
	reservation := os.NewFile(uintptr(descriptor), path)
	info, statErr := reservation.Stat()
	expected, pathErr := os.Stat(path)
	flags, flagErr := unix.FcntlInt(reservation.Fd(), unix.F_GETFL, 0)
	sameFile := statErr == nil && pathErr == nil && os.SameFile(info, expected)
	writable := flagErr == nil && flags&unix.O_ACCMODE == unix.O_RDWR
	if !sameFile || !info.Mode().IsRegular() || !writable {
		lock.Close(reservation)
		return nil, errors.New("invalid inherited elevation lock")
	}
	if err := unix.Flock(descriptor, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close(reservation)
		return nil, err
	}
	unix.CloseOnExec(descriptor)
	return reservation, nil
}

func hasNetAdmin(path string) bool {
	buf := make([]byte, 32) // fits VFS_CAP_REVISION_3 (24 bytes)
	n, err := unix.Getxattr(path, "security.capability", buf)
	return err == nil && n >= 8 && binary.LittleEndian.Uint32(buf[:4])&1 != 0 &&
		binary.LittleEndian.Uint32(buf[4:8])&netAdminCap != 0
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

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
