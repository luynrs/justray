//go:build linux

package elevate

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/lock"
)

const (
	self        = "/proc/self/exe"
	helperDir   = "/var/lib/justray/elevated"
	netAdminCap = 1 << 12 // CAP_NET_ADMIN
)

const installScript = `set -eu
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
mv -fT "$stage/justrayd" "$dir/justrayd-$uid"`

func Needed(err error) bool {
	if !errors.Is(err, os.ErrPermission) {
		return false
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	return unix.Capget(&header, &caps[0]) != nil || caps[0].Effective&netAdminCap == 0
}

func Restart(reservation *os.File, args ...string) error {
	if hasNetAdmin(self) {
		return errors.New("CAP_NET_ADMIN is not effective for this process")
	}
	helper := openHelper()
	if helper == nil {
		if err := installHelper(); err != nil {
			return err
		}
		if helper = openHelper(); helper == nil {
			return errors.New("cannot verify elevated daemon")
		}
	}
	defer lock.Close(helper)
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fd := reservation.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return err
	}
	defer unix.CloseOnExec(int(fd))
	env := append(os.Environ(), "JUSTRAY_ELEVATION_FD="+strconv.Itoa(int(fd)))
	return syscall.Exec(fdPath(helper), append([]string{os.Args[0]}, args...), env)
}

func openHelper() *os.File {
	uid := os.Getuid()
	helper := open(self, helperDir+"/justrayd-"+strconv.Itoa(uid), uid, 0o500)
	if helper != nil && !hasNetAdmin(fdPath(helper)) {
		lock.Close(helper)
		return nil
	}
	return helper
}

func installHelper() error {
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
	command := exec.CommandContext(ctx, program, "/bin/sh", "-c", installScript, "justrayd", helperDir, strconv.Itoa(os.Getuid()))
	command.Stdin = source
	if err := command.Run(); err != nil {
		return fmt.Errorf("cannot grant permissions: %w", cmp.Or(ctx.Err(), err))
	}
	return nil
}

func fdPath(file *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", file.Fd()) }

func hasNetAdmin(path string) bool {
	buf := make([]byte, 32) // fits VFS_CAP_REVISION_3 (24 bytes)
	n, err := unix.Getxattr(path, "security.capability", buf)
	return err == nil && n >= 8 && binary.LittleEndian.Uint32(buf[:4])&1 != 0 &&
		binary.LittleEndian.Uint32(buf[4:8])&netAdminCap != 0
}

func TakeReservation(path string) (*os.File, error) {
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
