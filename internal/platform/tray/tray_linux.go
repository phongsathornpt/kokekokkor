//go:build linux

package tray

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniPath      = "/StatusNotifierItem"
	sniInterface = "org.kde.StatusNotifierItem"
	menuPath     = "/MenuBar"
	menuIface    = "com.canonical.dbusmenu"

	menuIDStatus    int32 = 1
	menuIDSep1      int32 = 2
	menuIDOpenWebUI int32 = 3
	menuIDReopenTUI int32 = 4
	menuIDAutostart int32 = 5
	menuIDSep2      int32 = 6
	menuIDQuit      int32 = 7
)

type sniPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type dbusMenuLayoutItem struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

func platformTraySupported() bool {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return false
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return false
	}
	return true
}

func pngToARGB32(raw []byte) ([]sniPixmap, error) {
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	buf := make([]byte, w*h*4)
	idx := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			buf[idx] = byte(a >> 8)
			buf[idx+1] = byte(r >> 8)
			buf[idx+2] = byte(g >> 8)
			buf[idx+3] = byte(b >> 8)
			idx += 4
		}
	}
	return []sniPixmap{{Width: int32(w), Height: int32(h), Data: buf}}, nil
}

type linuxSNI struct {
	cfg Config
}

func (s *linuxSNI) Activate(_ int32, _ int32) *dbus.Error {
	if s.cfg.OnOpenWebUI != nil {
		go s.cfg.OnOpenWebUI()
	}
	return nil
}

func (s *linuxSNI) SecondaryActivate(_ int32, _ int32) *dbus.Error { return nil }
func (s *linuxSNI) ContextMenu(_ int32, _ int32) *dbus.Error       { return nil }
func (s *linuxSNI) Scroll(_ int32, _ string) *dbus.Error           { return nil }

type linuxMenu struct {
	mu          sync.Mutex
	revision    uint32
	statusLabel string
	autostart   bool
	cfg         Config
	conn        *dbus.Conn
	cancel      context.CancelFunc
}

func (m *linuxMenu) GetLayout(parentID int32, _ int32, _ []string) (uint32, dbusMenuLayoutItem, *dbus.Error) {
	m.mu.Lock()
	rev := m.revision
	status := m.statusLabel
	auto := m.autostart
	m.mu.Unlock()

	if parentID != 0 {
		return rev, dbusMenuLayoutItem{ID: parentID, Properties: map[string]dbus.Variant{}}, nil
	}
	autoLabel := "Auto-start on Login"
	if auto {
		autoLabel = "✓ Auto-start on Login"
	}
	item := func(id int32, label string, enabled bool) dbus.Variant {
		return dbus.MakeVariant(dbusMenuLayoutItem{
			ID: id,
			Properties: map[string]dbus.Variant{
				"label":   dbus.MakeVariant(label),
				"enabled": dbus.MakeVariant(enabled),
				"visible": dbus.MakeVariant(true),
			},
			Children: []dbus.Variant{},
		})
	}
	sep := func(id int32) dbus.Variant {
		return dbus.MakeVariant(dbusMenuLayoutItem{
			ID: id,
			Properties: map[string]dbus.Variant{
				"type":    dbus.MakeVariant("separator"),
				"visible": dbus.MakeVariant(true),
			},
			Children: []dbus.Variant{},
		})
	}
	root := dbusMenuLayoutItem{
		ID:         0,
		Properties: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
		Children: []dbus.Variant{
			item(menuIDStatus, status, false),
			sep(menuIDSep1),
			item(menuIDOpenWebUI, "Open Web UI", true),
			item(menuIDReopenTUI, "Reopen TUI", true),
			item(menuIDAutostart, autoLabel, true),
			sep(menuIDSep2),
			item(menuIDQuit, "Quit", true),
		},
	}
	return rev, root, nil
}

func (m *linuxMenu) GetGroupProperties(_ []int32, _ []string) ([]struct {
	ID    int32
	Props map[string]dbus.Variant
}, *dbus.Error) {
	return nil, nil
}

func (m *linuxMenu) GetProperty(_ int32, _ string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant(""), nil
}

func (m *linuxMenu) Event(id int32, eventID string, _ dbus.Variant, _ uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	switch id {
	case menuIDOpenWebUI:
		if m.cfg.OnOpenWebUI != nil {
			go m.cfg.OnOpenWebUI()
		}
	case menuIDReopenTUI:
		if m.cfg.OnReopenTUI != nil {
			go m.cfg.OnReopenTUI()
		}
	case menuIDAutostart:
		if IsAutoStartEnabled() {
			_ = DisableAutoStart()
		} else {
			_ = EnableAutoStart(m.cfg.ExecutablePath, m.cfg.AutostartArgs...)
		}
		m.update(m.statusLabel, IsAutoStartEnabled())
	case menuIDQuit:
		if m.cfg.OnQuit != nil {
			go m.cfg.OnQuit()
		}
		m.cancel()
	}
	return nil
}

func (m *linuxMenu) AboutToShow(_ int32) (bool, *dbus.Error) { return true, nil }

func (m *linuxMenu) update(statusLabel string, autostart bool) {
	m.mu.Lock()
	changed := statusLabel != m.statusLabel || autostart != m.autostart
	if changed {
		m.statusLabel = statusLabel
		m.autostart = autostart
		m.revision++
	}
	rev := m.revision
	m.mu.Unlock()
	if changed {
		_ = m.conn.Emit(menuPath, menuIface+".LayoutUpdated", rev, int32(0))
	}
}

func runPlatformTray(ctx context.Context, cfg Config) error {
	if !platformTraySupported() {
		return fmt.Errorf("system tray unavailable (requires DBUS_SESSION_BUS_ADDRESS and DISPLAY/WAYLAND_DISPLAY)")
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		return fmt.Errorf("connect session dbus: %w", err)
	}
	defer conn.Close()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	busName := fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid())
	reply, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("request dbus name %s: %v", busName, err)
	}
	defer conn.ReleaseName(busName)

	state := cfg.InitialState
	pixmap, err := pngToARGB32(IconPNG(state))
	if err != nil {
		return fmt.Errorf("decode tray icon: %w", err)
	}
	statusLabel := fmt.Sprintf("kokekokkor :%d — Ready", cfg.Port)
	if cfg.Status != nil {
		if _, lbl := cfg.Status(); lbl != "" {
			statusLabel = lbl
		}
	}

	sni := &linuxSNI{cfg: cfg}
	menu := &linuxMenu{
		revision:    1,
		statusLabel: statusLabel,
		autostart:   IsAutoStartEnabled(),
		cfg:         cfg,
		conn:        conn,
		cancel:      cancel,
	}

	if err := conn.Export(sni, sniPath, sniInterface); err != nil {
		return err
	}
	if err := conn.Export(menu, menuPath, menuIface); err != nil {
		return err
	}
	propsSpec := prop.Map{
		sniInterface: {
			"Category":   {Value: "ApplicationStatus", Writable: false},
			"Id":         {Value: "kokekokkor", Writable: false},
			"Title":      {Value: "kokekokkor", Writable: false},
			"Status":     {Value: "Active", Writable: false},
			"IconPixmap": {Value: pixmap, Writable: false, Emit: prop.EmitTrue},
			"ItemIsMenu": {Value: true, Writable: false},
			"Menu":       {Value: dbus.ObjectPath(menuPath), Writable: false},
		},
	}
	props, err := prop.Export(conn, sniPath, propsSpec)
	if err != nil {
		return err
	}
	_ = conn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: sniPath,
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: sniInterface, Methods: introspect.Methods(sni)},
		},
	}), sniPath, "org.freedesktop.DBus.Introspectable")
	_ = conn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: menuPath,
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			{Name: menuIface, Methods: introspect.Methods(menu)},
		},
	}), menuPath, "org.freedesktop.DBus.Introspectable")

	watcher := conn.Object("org.kde.StatusNotifierWatcher", "/StatusNotifierWatcher")
	if call := watcher.Call("org.kde.StatusNotifierWatcher.RegisterStatusNotifierItem", 0, busName); call.Err != nil {
		return fmt.Errorf("register StatusNotifierItem: %w", call.Err)
	}

	ticker := time.NewTicker(time.Duration(cfg.StatusPollEvery) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-ticker.C:
			nextState := StateReady
			lbl := statusLabel
			if cfg.Status != nil {
				ready, l := cfg.Status()
				if !ready {
					nextState = StateError
				}
				if l != "" {
					lbl = l
				}
			}
			menu.update(lbl, IsAutoStartEnabled())
			if nextState != state {
				state = nextState
				if nextPixmap, err := pngToARGB32(IconPNG(state)); err == nil {
					props.SetMust(sniInterface, "IconPixmap", nextPixmap)
					_ = conn.Emit(sniPath, sniInterface+".NewIcon")
				}
			}
		}
	}
}
