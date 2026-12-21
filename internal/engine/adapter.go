package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	sbox "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	boxsettings "github.com/sagernet/sing-box/common/settings"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/filemanager"

	"github.com/luynrs/justray/internal/domain"
	"github.com/luynrs/justray/internal/engine/outbound"
	"github.com/luynrs/justray/internal/ipc"
	"github.com/luynrs/justray/internal/platform/elevate"
	"github.com/luynrs/justray/internal/platform/link"
)

type box struct {
	lifetime   context.Context
	runtime    context.Context
	cancel     context.CancelFunc
	settings   domain.Settings // settings used to build the running instance
	logPath    string
	probeSlots chan struct{}

	inst        *sbox.Box
	tun         bool
	node        string
	nodeID      string
	systemProxy boxsettings.SystemProxy
}

func New(ctx context.Context, logPath string) Engine {
	return &box{lifetime: ctx, logPath: logPath, probeSlots: make(chan struct{}, 8)}
}

func (e *box) Apply(ctx context.Context, spec Spec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if spec.Tun && elevate.Needed(syscall.EPERM) {
		return syscall.EPERM
	}
	config, key, err := outbound.Prepare(spec.Node)
	if err != nil {
		return err
	}
	configChanged := e.node != key
	nodeChanged := e.nodeID != spec.Node.ID
	tunChanged := spec.Tun != e.tun
	proxyChanged := (e.systemProxy != nil) != spec.systemProxy()
	switch {
	case e.inst == nil || proxyChanged || configChanged && tunChanged || rebuilds(e.settings, spec.Settings, spec.Tun):
		if err := e.Stop(); err != nil {
			return err
		}
		err = e.start(ctx, spec, config)
	case configChanged:
		err = e.swap(ctx, config, !nodeChanged && spec.Node.ID != "")
	case tunChanged && spec.Tun:
		err = e.tunAdd(ctx)
	case tunChanged:
		err = e.tunRemove()
	}
	if err == nil {
		if nodeChanged && !configChanged && e.nodeID != "" {
			e.proxy().interrupt()
		}
		e.node, e.nodeID = key, spec.Node.ID
	}
	return err
}

type engineFiles struct {
	filemanager.Manager
	logPath string
}

func (m engineFiles) OpenFile(path string, flags int, perm os.FileMode) (*os.File, error) {
	if path == m.logPath {
		return ipc.OpenLog(path)
	}
	return m.Manager.OpenFile(path, flags, perm)
}

func (e *box) start(ctx context.Context, spec Spec, config outbound.Config) error {
	ctx, finish := context.WithTimeout(ctx, C.StartTimeout)
	defer finish()
	if err := ctx.Err(); err != nil {
		return err
	}

	lifetime, cancel := context.WithCancel(e.lifetime)
	stop := context.AfterFunc(ctx, cancel)
	defer func() {
		if e.inst == nil {
			cancel()
		}
	}()
	lifetime = withRegistry(lifetime)
	if e.logPath != "" {
		lifetime = filemanager.WithDefault(lifetime, "", "", os.Getuid(), os.Getgid())
		manager := service.FromContext[filemanager.Manager](lifetime)
		lifetime = service.ContextWith[filemanager.Manager](lifetime, engineFiles{manager, e.logPath})
	}
	options := build(config, spec.Settings, e.logPath, spec.Tun)
	if runtime.GOOS == "darwin" && os.Geteuid() == 0 && options.Experimental != nil {
		const dir = "/var/db/justray"
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare rule-set cache: %w", err)
		}
		userID, err := strconv.ParseUint(cmp.Or(os.Getenv("JUSTRAY_UID"), "0"), 10, 32)
		if err != nil {
			return fmt.Errorf("invalid JUSTRAY_UID: %w", err)
		}
		options.Experimental.CacheFile.Path = filepath.Join(dir, fmt.Sprintf("cache-%d.db", userID))
	}
	inst, err := startBox(lifetime, options)
	for retry := 0; spec.Tun && retry < 2 && errors.Is(err, syscall.EBUSY); retry++ {
		link.Delete(domain.Interface)
		inst, err = startBox(lifetime, options)
	}
	if err != nil {
		return cmp.Or(ctx.Err(), err)
	}
	if !stop() {
		_ = inst.Close()
		return ctx.Err()
	}
	if spec.systemProxy() {
		addr := metadata.ParseSocksaddrHostPort("127.0.0.1", uint16(spec.Settings.Port))
		proxy, err := boxsettings.NewSystemProxy(lifetime, addr, true, nil)
		if err != nil {
			return errors.Join(fmt.Errorf("initialize system proxy: %w", err), inst.Close())
		}
		if err := proxy.Enable(); err != nil {
			return errors.Join(fmt.Errorf("set system proxy: %w", err), proxy.Disable(), proxy.Close(), inst.Close())
		}
		e.systemProxy = proxy
	}
	e.inst = inst
	e.runtime, e.cancel = lifetime, cancel
	e.settings, e.tun = spec.Settings, spec.Tun
	return nil
}

func startBox(ctx context.Context, options option.Options) (*sbox.Box, error) {
	inst, err := sbox.New(sbox.Options{Options: options, Context: ctx})
	if err != nil {
		return nil, err
	}
	return inst, inst.Start()
}

func (e *box) proxy() *proxyOutbound {
	managed, _ := e.inst.Outbound().Outbound(tagProxy)
	return managed.(*proxyOutbound)
}

func (e *box) swap(ctx context.Context, config outbound.Config, keep bool) error {
	if err := e.proxy().swap(ctx, e.runtime, config, keep); err != nil {
		return err
	}
	if invalidator, ok := e.inst.Router().(adapter.ReachabilityInvalidator); ok {
		invalidator.InvalidateReachability()
	}
	if detour(e.settings) != "" {
		for _, transport := range service.FromContext[adapter.DNSTransportManager](e.runtime).Transports() {
			if transport.OutboundTag() == tagProxy {
				transport.Reset()
			}
		}
		service.FromContext[adapter.DNSRouter](e.runtime).ClearCache()
	}
	return nil
}

func (e *box) tunAdd(ctx context.Context) error {
	manager := e.inst.Inbound()
	in, ok := manager.Get(tagTun)
	if !ok {
		logger := e.inst.LogFactory().NewLogger("inbound/tun[tun-in]")
		if err := manager.Create(e.runtime, e.inst.Router(), logger, tagTun, C.TypeTun, tunInbound(e.settings).Options); err != nil {
			return err
		}
		in, _ = manager.Get(tagTun)
	}
	tun := in.(*managedTun)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := tun.init(e.runtime)
		for _, stage := range adapter.ListStartStages[1:] {
			if err != nil {
				break
			}
			err = tun.Start(stage, nil)
		}
		err = cmp.Or(err, ctx.Err())
		if err == nil {
			e.tun = true
			return nil
		}
		_ = tun.stop()
		if !errors.Is(err, syscall.EBUSY) || attempt == 2 {
			return err
		}
		link.Delete(domain.Interface)
	}
}

func (e *box) tunRemove() error {
	in, _ := e.inst.Inbound().Get(tagTun)
	if err := in.(*managedTun).stop(); err != nil {
		return err
	}
	e.tun = false
	link.Delete(domain.Interface)
	return nil
}

func (e *box) Stop() error {
	if e.inst == nil {
		return nil
	}
	defer e.cancel()
	var err error
	if e.systemProxy != nil {
		err = errors.Join(e.systemProxy.Disable(), e.systemProxy.Close())
		e.systemProxy = nil
	}
	if inbound, loaded := e.inst.Inbound().Get(tagTun); loaded {
		err = errors.Join(err, inbound.(*managedTun).stop())
	}
	err = errors.Join(err, e.inst.Close())
	if e.tun {
		link.Delete(domain.Interface)
	}
	e.inst, e.runtime, e.cancel, e.tun = nil, nil, nil, false
	e.node, e.nodeID = "", ""
	return err
}

func (e *box) Running() bool {
	return e.inst != nil
}
