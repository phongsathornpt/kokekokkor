//go:build windows

package tray

import (
	"context"
	"encoding/binary"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon         = user32.NewProc("DestroyIcon")
	procSetTimer            = user32.NewProc("SetTimer")
	procKillTimer           = user32.NewProc("KillTimer")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmCommand     = 0x0111
	wmTimer       = 0x0113
	wmTrayIcon    = 0x8000 + 1
	wmRButtonUp   = 0x0205
	wmLButtonUp   = 0x0202
	nimAdd        = 0x00000000
	nimModify     = 0x00000001
	nimDelete     = 0x00000002
	nifMessage    = 0x00000001
	nifIcon       = 0x00000002
	nifTip        = 0x00000004
	mfString      = 0x00000000
	mfGrayed      = 0x00000001
	mfSeparator   = 0x00000800
	tpmBottomAln  = 0x0020
	tpmRightBtn   = 0x0002
	idOpenWebUI   = 1001
	idReopenTUI   = 1002
	idAutostart   = 1003
	idQuit        = 1004
	timerStatusID = 1
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type point struct{ x, y int32 }

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
}

var (
	winTrayMu     sync.Mutex
	winTrayActive *winTray
)

type winTray struct {
	cfg   Config
	ctx   context.Context
	hwnd  uintptr
	icon  uintptr
	state IconState
	tip   string
}

func platformTraySupported() bool { return true }

// iconFromICO selects the 32x32 (or largest) image inside a multi-size .ico.
func iconFromICO(ico []byte) uintptr {
	if len(ico) < 22 {
		return 0
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	bestOff, bestLen, bestScore := 0, 0, -1
	for i := 0; i < count; i++ {
		off := 6 + i*16
		if off+16 > len(ico) {
			break
		}
		w := int(ico[off])
		if w == 0 {
			w = 256
		}
		size := int(binary.LittleEndian.Uint32(ico[off+8 : off+12]))
		imgOff := int(binary.LittleEndian.Uint32(ico[off+12 : off+16]))
		if imgOff+size > len(ico) {
			continue
		}
		score := w
		if w == 32 {
			score = 1000
		}
		if score > bestScore {
			bestScore = score
			bestOff = imgOff
			bestLen = size
		}
	}
	if bestLen == 0 {
		return 0
	}
	h, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&ico[bestOff])),
		uintptr(bestLen),
		1,
		0x00030000,
		32,
		32,
		0,
	)
	return h
}

func (t *winTray) setNotifyIcon(action uint32) {
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = t.hwnd
	nid.uID = 1
	nid.uFlags = nifMessage | nifIcon | nifTip
	nid.uCallbackMessage = wmTrayIcon
	nid.hIcon = t.icon
	if u16, err := windows.UTF16FromString(t.tip); err == nil {
		copy(nid.szTip[:], u16)
	}
	procShellNotifyIconW.Call(uintptr(action), uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) showMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	status := t.tip
	if t.cfg.Status != nil {
		if _, lbl := t.cfg.Status(); lbl != "" {
			status = lbl
		}
	}
	autoLabel := "Auto-start on Login"
	if IsAutoStartEnabled() {
		autoLabel = "✓ Auto-start on Login"
	}
	appendItem := func(flags uintptr, id uintptr, label string) {
		p, _ := windows.UTF16PtrFromString(label)
		procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
	}
	appendItem(mfString|mfGrayed, 0, status)
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendItem(mfString, idOpenWebUI, "Open Web UI")
	appendItem(mfString, idReopenTUI, "Reopen TUI")
	appendItem(mfString, idAutostart, autoLabel)
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendItem(mfString, idQuit, "Quit")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd)
	procTrackPopupMenu.Call(menu, tpmBottomAln|tpmRightBtn, uintptr(pt.x), uintptr(pt.y), 0, t.hwnd, 0)
}

func winWndProc(hwnd uintptr, uMsg uint32, wParam, lParam uintptr) uintptr {
	winTrayMu.Lock()
	t := winTrayActive
	winTrayMu.Unlock()
	if t == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
		return r
	}
	switch uMsg {
	case wmTrayIcon:
		if lParam == wmRButtonUp || lParam == wmLButtonUp {
			t.showMenu()
		}
		return 0
	case wmCommand:
		switch wParam & 0xffff {
		case idOpenWebUI:
			if t.cfg.OnOpenWebUI != nil {
				go t.cfg.OnOpenWebUI()
			}
		case idReopenTUI:
			if t.cfg.OnReopenTUI != nil {
				go t.cfg.OnReopenTUI()
			}
		case idAutostart:
			if IsAutoStartEnabled() {
				_ = DisableAutoStart()
			} else {
				_ = EnableAutoStart(t.cfg.ExecutablePath, t.cfg.AutostartArgs...)
			}
		case idQuit:
			if t.cfg.OnQuit != nil {
				go t.cfg.OnQuit()
			}
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
		return 0
	case wmTimer:
		select {
		case <-t.ctx.Done():
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
			return 0
		default:
		}
		if t.cfg.Status != nil {
			ready, lbl := t.cfg.Status()
			nextState := StateReady
			if !ready {
				nextState = StateError
			}
			if lbl != "" {
				t.tip = lbl
			}
			if nextState != t.state {
				if nextIcon := iconFromICO(IconICO(nextState)); nextIcon != 0 {
					if t.icon != 0 {
						procDestroyIcon.Call(t.icon)
					}
					t.icon = nextIcon
					t.state = nextState
				}
			}
			t.setNotifyIcon(nimModify)
		}
		return 0
	case wmClose:
		procKillTimer.Call(hwnd, timerStatusID)
		t.setNotifyIcon(nimDelete)
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
	return r
}

func runPlatformTray(ctx context.Context, cfg Config) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := windows.UTF16PtrFromString("KokekokkorTrayClass")
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(winWndProc),
		hInstance:     hInst,
		lpszClassName: clsName,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(clsName)),
		0, 0, 0, 0, 0, 0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("create tray message window: %w", err)
	}

	t := &winTray{
		cfg:   cfg,
		ctx:   ctx,
		hwnd:  hwnd,
		icon:  iconFromICO(IconICO(cfg.InitialState)),
		state: cfg.InitialState,
		tip:   fmt.Sprintf("kokekokkor :%d", cfg.Port),
	}
	if t.icon != 0 {
		defer procDestroyIcon.Call(t.icon)
	}
	winTrayMu.Lock()
	winTrayActive = t
	winTrayMu.Unlock()
	defer func() {
		winTrayMu.Lock()
		if winTrayActive == t {
			winTrayActive = nil
		}
		winTrayMu.Unlock()
	}()

	t.setNotifyIcon(nimAdd)
	procSetTimer.Call(hwnd, timerStatusID, uintptr(cfg.StatusPollEvery*1000), 0)

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}
