//go:build darwin

package tray

import (
	"context"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	nsApplicationActivationPolicyAccessory = 2
	nsVariableStatusItemLength             = -1.0
	nsEventMaskAny                         = ^uint64(0)
)

type nsSize struct {
	width  float64
	height float64
}

var (
	darwinOnce       sync.Once
	darwinLoadErr    error
	darwinTargetCls  objc.Class
	darwinActiveMu   sync.Mutex
	darwinActiveInst *darwinTray
)

type darwinTray struct {
	cfg           Config
	ctx           context.Context
	app           objc.ID
	statusBar     objc.ID
	statusItem    objc.ID
	statusMenuItm objc.ID
	autoMenuItem  objc.ID
	timer         objc.ID
	target        objc.ID
	stopped       bool
	stopOnce      sync.Once
}

func platformTraySupported() bool { return true }

func initDarwinRuntime() error {
	darwinOnce.Do(func() {
		if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			darwinLoadErr = fmt.Errorf("load Foundation: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			darwinLoadErr = fmt.Errorf("load AppKit: %w", err)
			return
		}
		super := objc.GetClass("NSObject")
		cls, err := objc.RegisterClass(
			"KokekokkorTrayTarget",
			super,
			nil,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("openWebUI:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
						if t := currentDarwinTray(); t != nil && t.cfg.OnOpenWebUI != nil {
							go t.cfg.OnOpenWebUI()
						}
					},
				},
				{
					Cmd: objc.RegisterName("reopenTUI:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
						if t := currentDarwinTray(); t != nil && t.cfg.OnReopenTUI != nil {
							go t.cfg.OnReopenTUI()
						}
					},
				},
				{
					Cmd: objc.RegisterName("toggleAutostart:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
						if t := currentDarwinTray(); t != nil {
							t.toggleAutostart()
						}
					},
				},
				{
					Cmd: objc.RegisterName("quitApp:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
						if t := currentDarwinTray(); t != nil {
							if t.cfg.OnQuit != nil {
								go t.cfg.OnQuit()
							}
							t.stop()
						}
					},
				},
				{
					Cmd: objc.RegisterName("tick:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
						if t := currentDarwinTray(); t != nil {
							select {
							case <-t.ctx.Done():
								t.stop()
								return
							default:
							}
							t.refreshLabels()
						}
					},
				},
			},
		)
		if err != nil {
			darwinLoadErr = fmt.Errorf("register KokekokkorTrayTarget: %w", err)
			return
		}
		darwinTargetCls = cls
	})
	return darwinLoadErr
}

func currentDarwinTray() *darwinTray {
	darwinActiveMu.Lock()
	defer darwinActiveMu.Unlock()
	return darwinActiveInst
}

func nsString(s string) objc.ID {
	cls := objc.GetClass("NSString")
	return objc.Send[objc.ID](objc.ID(cls), objc.RegisterName("stringWithUTF8String:"), s)
}

func buildTemplateImage() objc.ID {
	oneX, twoX := TemplatePNGs()
	nsImageCls := objc.GetClass("NSImage")
	nsDataCls := objc.GetClass("NSData")
	nsBitmapCls := objc.GetClass("NSBitmapImageRep")

	img := objc.Send[objc.ID](
		objc.Send[objc.ID](objc.ID(nsImageCls), objc.RegisterName("alloc")),
		objc.RegisterName("initWithSize:"),
		nsSize{width: 18, height: 18},
	)
	for _, raw := range [][]byte{oneX, twoX} {
		if len(raw) == 0 {
			continue
		}
		data := objc.Send[objc.ID](
			objc.ID(nsDataCls),
			objc.RegisterName("dataWithBytes:length:"),
			uintptr(unsafe.Pointer(&raw[0])),
			uint64(len(raw)),
		)
		rep := objc.Send[objc.ID](objc.ID(nsBitmapCls), objc.RegisterName("imageRepWithData:"), data)
		if rep != 0 {
			objc.Send[objc.ID](rep, objc.RegisterName("setSize:"), nsSize{width: 18, height: 18})
			objc.Send[struct{}](img, objc.RegisterName("addRepresentation:"), rep)
		}
	}
	objc.Send[struct{}](img, objc.RegisterName("setTemplate:"), true)
	return img
}

func newMenuItem(title string, action objc.SEL, keyEquiv string, target objc.ID, enabled bool) objc.ID {
	cls := objc.GetClass("NSMenuItem")
	item := objc.Send[objc.ID](
		objc.Send[objc.ID](objc.ID(cls), objc.RegisterName("alloc")),
		objc.RegisterName("initWithTitle:action:keyEquivalent:"),
		nsString(title),
		action,
		nsString(keyEquiv),
	)
	if target != 0 && action != 0 {
		objc.Send[struct{}](item, objc.RegisterName("setTarget:"), target)
	}
	objc.Send[struct{}](item, objc.RegisterName("setEnabled:"), enabled)
	return item
}

func runPlatformTray(ctx context.Context, cfg Config) error {
	if err := initDarwinRuntime(); err != nil {
		return err
	}

	pool := objc.Send[objc.ID](
		objc.Send[objc.ID](objc.ID(objc.GetClass("NSAutoreleasePool")), objc.RegisterName("alloc")),
		objc.RegisterName("init"),
	)
	defer objc.Send[struct{}](pool, objc.RegisterName("drain"))

	app := objc.Send[objc.ID](objc.ID(objc.GetClass("NSApplication")), objc.RegisterName("sharedApplication"))
	objc.Send[bool](app, objc.RegisterName("setActivationPolicy:"), int64(nsApplicationActivationPolicyAccessory))

	target := objc.Send[objc.ID](
		objc.Send[objc.ID](objc.ID(darwinTargetCls), objc.RegisterName("alloc")),
		objc.RegisterName("init"),
	)

	statusBar := objc.Send[objc.ID](objc.ID(objc.GetClass("NSStatusBar")), objc.RegisterName("systemStatusBar"))
	statusItem := objc.Send[objc.ID](statusBar, objc.RegisterName("statusItemWithLength:"), float64(nsVariableStatusItemLength))
	objc.Send[objc.ID](statusItem, objc.RegisterName("retain"))

	button := objc.Send[objc.ID](statusItem, objc.RegisterName("button"))
	if button != 0 {
		img := buildTemplateImage()
		objc.Send[struct{}](button, objc.RegisterName("setImage:"), img)
		objc.Send[struct{}](button, objc.RegisterName("setToolTip:"), nsString(fmt.Sprintf("kokekokkor :%d", cfg.Port)))
	}

	menu := objc.Send[objc.ID](
		objc.Send[objc.ID](objc.ID(objc.GetClass("NSMenu")), objc.RegisterName("alloc")),
		objc.RegisterName("initWithTitle:"),
		nsString("kokekokkor"),
	)
	objc.Send[struct{}](menu, objc.RegisterName("setAutoenablesItems:"), false)

	sepCls := objc.GetClass("NSMenuItem")
	statusText := fmt.Sprintf("kokekokkor :%d — Ready", cfg.Port)
	if cfg.Status != nil {
		if _, label := cfg.Status(); label != "" {
			statusText = label
		}
	}
	statusMenuItm := newMenuItem(statusText, 0, "", 0, false)
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), statusMenuItm)
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), objc.Send[objc.ID](objc.ID(sepCls), objc.RegisterName("separatorItem")))
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), newMenuItem("Open Web UI", objc.RegisterName("openWebUI:"), "", target, true))
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), newMenuItem("Reopen TUI", objc.RegisterName("reopenTUI:"), "", target, true))

	autoItem := newMenuItem(autostartMenuTitle(), objc.RegisterName("toggleAutostart:"), "", target, true)
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), autoItem)
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), objc.Send[objc.ID](objc.ID(sepCls), objc.RegisterName("separatorItem")))
	objc.Send[struct{}](menu, objc.RegisterName("addItem:"), newMenuItem("Quit", objc.RegisterName("quitApp:"), "", target, true))

	objc.Send[struct{}](statusItem, objc.RegisterName("setMenu:"), menu)

	timer := objc.Send[objc.ID](
		objc.ID(objc.GetClass("NSTimer")),
		objc.RegisterName("scheduledTimerWithTimeInterval:target:selector:userInfo:repeats:"),
		float64(cfg.StatusPollEvery),
		target,
		objc.RegisterName("tick:"),
		objc.ID(0),
		true,
	)

	t := &darwinTray{
		cfg:           cfg,
		ctx:           ctx,
		app:           app,
		statusBar:     statusBar,
		statusItem:    statusItem,
		statusMenuItm: statusMenuItm,
		autoMenuItem:  autoItem,
		timer:         timer,
		target:        target,
	}
	darwinActiveMu.Lock()
	darwinActiveInst = t
	darwinActiveMu.Unlock()

	defer func() {
		t.removeStatusItem()
		darwinActiveMu.Lock()
		if darwinActiveInst == t {
			darwinActiveInst = nil
		}
		darwinActiveMu.Unlock()
	}()

	objc.Send[struct{}](app, objc.RegisterName("run"))
	return nil
}

func (t *darwinTray) refreshLabels() {
	if t.cfg.Status != nil {
		_, label := t.cfg.Status()
		if label != "" {
			objc.Send[struct{}](t.statusMenuItm, objc.RegisterName("setTitle:"), nsString(label))
		}
	}
	objc.Send[struct{}](t.autoMenuItem, objc.RegisterName("setTitle:"), nsString(autostartMenuTitle()))
}

func (t *darwinTray) toggleAutostart() {
	if IsAutoStartEnabled() {
		_ = DisableAutoStart()
	} else {
		_ = EnableAutoStart(t.cfg.ExecutablePath, t.cfg.AutostartArgs...)
	}
	objc.Send[struct{}](t.autoMenuItem, objc.RegisterName("setTitle:"), nsString(autostartMenuTitle()))
}

func (t *darwinTray) removeStatusItem() {
	if t.timer != 0 {
		objc.Send[struct{}](t.timer, objc.RegisterName("invalidate"))
		t.timer = 0
	}
	if t.statusBar != 0 && t.statusItem != 0 {
		objc.Send[struct{}](t.statusBar, objc.RegisterName("removeStatusItem:"), t.statusItem)
		t.statusItem = 0
	}
}

func (t *darwinTray) stop() {
	t.stopOnce.Do(func() {
		t.stopped = true
		t.removeStatusItem()
		objc.Send[struct{}](t.app, objc.RegisterName("stop:"), objc.ID(0))
		// Post a dummy application-defined event so [NSApp run] wakes up immediately.
		nsEventCls := objc.GetClass("NSEvent")
		nsPointZero := nsSize{width: 0, height: 0}
		evt := objc.Send[objc.ID](
			objc.ID(nsEventCls),
			objc.RegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
			int64(15), // NSEventTypeApplicationDefined
			nsPointZero,
			uint64(0),
			float64(0),
			int64(0),
			objc.ID(0),
			int16(0),
			int64(0),
			int64(0),
		)
		if evt != 0 {
			objc.Send[struct{}](t.app, objc.RegisterName("postEvent:atStart:"), evt, true)
		}
	})
}

func autostartMenuTitle() string {
	if IsAutoStartEnabled() {
		return "✓ Auto-start on Login"
	}
	return "Auto-start on Login"
}

var _ = nsEventMaskAny
