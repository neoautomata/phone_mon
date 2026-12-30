//go:build linux

package localui

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniObjectPath  = dbus.ObjectPath("/StatusNotifierItem")
	menuObjectPath = dbus.ObjectPath("/MenuBar")
	sniInterface   = "org.kde.StatusNotifierItem"
	menuInterface  = "com.canonical.dbusmenu"

	linuxMenuStatusID      int32 = 1
	linuxMenuSepID         int32 = 2
	linuxMenuOpenUIID      int32 = 3
	linuxMenuSyncNowID     int32 = 4
	linuxMenuCheckUpdateID int32 = 5
)

type sniPixmap struct {
	Width  int32
	Height int32
	Pixels []byte
}

type sniTooltip struct {
	IconName    string
	IconPixmap  []sniPixmap
	Title       string
	Description string
}

type dbusMenuLayout struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

type dbusMenuPropGroup struct {
	ID    int32
	Props map[string]dbus.Variant
}

type linuxTrayApp struct {
	ctx      context.Context
	conn     *dbus.Conn
	client   Client
	launcher uiLauncher
	sniProps *prop.Properties

	mu       sync.RWMutex
	status   *StatusSnapshot
	revision uint32
}

func (a *linuxTrayApp) baseCtx() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

// RunTray runs the unprivileged Linux StatusNotifierItem system tray icon for a monitored user.
// It exits immediately without registering a tray icon when the calling user is not monitored.
func RunTray(ctx context.Context, client Client) error {
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	initResp, initErr := client.Do(initCtx, ControlRequest{Action: ActionStatus})
	cancel()
	if initErr == nil && !initResp.Monitored {
		return nil
	}

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("connect session D-Bus: %w", err)
	}
	defer func() {
		// Ignore session D-Bus close error on tray exit.
		_ = conn.Close()
	}()

	app := &linuxTrayApp{
		ctx:      ctx,
		conn:     conn,
		client:   client,
		revision: 1,
	}
	if initErr == nil {
		app.status = initResp.Status
	}
	defer app.launcher.Close()

	sni := &sniHandler{app: app}
	menu := &menuHandler{app: app}

	if err := conn.Export(sni, sniObjectPath, sniInterface); err != nil {
		return fmt.Errorf("export StatusNotifierItem: %w", err)
	}
	if err := conn.Export(menu, menuObjectPath, menuInterface); err != nil {
		return fmt.Errorf("export dbusmenu: %w", err)
	}

	sniPropSpec := map[string]map[string]*prop.Prop{
		sniInterface: {
			"Category":   {Value: "ApplicationStatus", Writable: false, Emit: prop.EmitTrue},
			"Id":         {Value: "phonemon-tray", Writable: false, Emit: prop.EmitTrue},
			"Title":      {Value: "PhoneMon", Writable: false, Emit: prop.EmitTrue},
			"Status":     {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"WindowId":   {Value: int32(0), Writable: false, Emit: prop.EmitFalse},
			"ItemIsMenu": {Value: false, Writable: false, Emit: prop.EmitFalse},
			"Menu":       {Value: menuObjectPath, Writable: false, Emit: prop.EmitFalse},
			"IconName":   {Value: "", Writable: false, Emit: prop.EmitTrue},
			"IconPixmap": {Value: app.currentPixmap(), Writable: true, Emit: prop.EmitTrue},
			"ToolTip":    {Value: app.currentTooltip(), Writable: true, Emit: prop.EmitTrue},
		},
	}
	sniProps, err := prop.Export(conn, sniObjectPath, sniPropSpec)
	if err != nil {
		return fmt.Errorf("export StatusNotifierItem properties: %w", err)
	}
	app.sniProps = sniProps

	menuPropSpec := map[string]map[string]*prop.Prop{
		menuInterface: {
			"Version":       {Value: uint32(3), Writable: false, Emit: prop.EmitFalse},
			"TextDirection": {Value: "ltr", Writable: false, Emit: prop.EmitFalse},
			"Status":        {Value: "normal", Writable: false, Emit: prop.EmitFalse},
			"IconThemePath": {Value: []string{}, Writable: false, Emit: prop.EmitFalse},
		},
	}
	menuProps, err := prop.Export(conn, menuObjectPath, menuPropSpec)
	if err != nil {
		return fmt.Errorf("export dbusmenu properties: %w", err)
	}

	sniIntro := &introspect.Node{
		Name: string(sniObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       sniInterface,
				Methods:    introspect.Methods(sni),
				Properties: sniProps.Introspection(sniInterface),
			},
		},
	}
	if err := conn.Export(introspect.NewIntrospectable(sniIntro), sniObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return fmt.Errorf("export StatusNotifierItem introspection: %w", err)
	}

	menuIntro := &introspect.Node{
		Name: string(menuObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       menuInterface,
				Methods:    introspect.Methods(menu),
				Properties: menuProps.Introspection(menuInterface),
			},
		},
	}
	if err := conn.Export(introspect.NewIntrospectable(menuIntro), menuObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return fmt.Errorf("export dbusmenu introspection: %w", err)
	}

	watcher := conn.Object("org.kde.StatusNotifierWatcher", "/StatusNotifierWatcher")
	// Ignore registration error when no StatusNotifierWatcher is running in the desktop session.
	_ = watcher.Call("org.kde.StatusNotifierWatcher.RegisterStatusNotifierItem", 0, conn.Names()[0]).Err

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			reqCtx, reqCancel := context.WithTimeout(ctx, 5*time.Second)
			resp, err := client.Do(reqCtx, ControlRequest{Action: ActionStatus})
			reqCancel()
			if err == nil && !resp.Monitored {
				return nil
			}
			app.setStatus(resp.Status, err == nil)
		}
	}
}

func (a *linuxTrayApp) currentStatus() *StatusSnapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.status == nil {
		return nil
	}
	cp := *a.status
	return &cp
}

func (a *linuxTrayApp) setStatus(st *StatusSnapshot, ok bool) {
	a.mu.Lock()
	if ok {
		a.status = st
	} else {
		a.status = nil
	}
	a.revision++
	rev := a.revision
	a.mu.Unlock()

	if a.ctx != nil && a.ctx.Err() != nil {
		return
	}
	if a.sniProps != nil {
		if err := a.sniProps.Set(sniInterface, "IconPixmap", dbus.MakeVariant(a.currentPixmap())); err != nil {
			// Ignore D-Bus property update errors (such as dbus.ErrClosed) during tray shutdown.
			return
		}
		if err := a.sniProps.Set(sniInterface, "ToolTip", dbus.MakeVariant(a.currentTooltip())); err != nil {
			// Ignore D-Bus property update errors (such as dbus.ErrClosed) during tray shutdown.
			return
		}
	}
	if a.conn == nil {
		return
	}
	// Ignore D-Bus signal emit errors during best-effort tray UI refreshes.
	_ = a.conn.Emit(sniObjectPath, sniInterface+".NewIcon")
	// Ignore D-Bus signal emit errors during best-effort tray UI refreshes.
	_ = a.conn.Emit(sniObjectPath, sniInterface+".NewToolTip")
	// Ignore D-Bus signal emit errors during best-effort tray UI refreshes.
	_ = a.conn.Emit(menuObjectPath, menuInterface+".LayoutUpdated", rev, int32(0))
}

func (a *linuxTrayApp) currentPixmap() []sniPixmap {
	var r, g, b byte
	switch classifyTrayState(a.currentStatus()) {
	case trayStateHealthy:
		r, g, b = 63, 185, 80
	case trayStateAttention:
		r, g, b = 210, 153, 34
	default:
		r, g, b = 139, 148, 158
	}
	return []sniPixmap{{
		Width:  16,
		Height: 16,
		Pixels: buildCircleIconRGBA(r, g, b, true),
	}}
}

func (a *linuxTrayApp) currentTooltip() sniTooltip {
	st := a.currentStatus()
	return sniTooltip{
		Title:       "PhoneMon",
		Description: trayTooltipText(st),
	}
}

func (a *linuxTrayApp) refreshStatusAsync() {
	base := a.baseCtx()
	if base.Err() != nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(base, 5*time.Second)
	defer cancel()
	resp, err := a.client.Do(reqCtx, ControlRequest{Action: ActionStatus})
	if err == nil && resp.Monitored && base.Err() == nil {
		a.setStatus(resp.Status, true)
	}
}

type sniHandler struct {
	app *linuxTrayApp
}

func (h *sniHandler) Activate(_, _ int32) *dbus.Error {
	go func() {
		// Ignore browser open error on asynchronous tray click because tray runs without interactive stderr.
		_ = h.app.launcher.Open(h.app.client)
	}()
	return nil
}

func (h *sniHandler) SecondaryActivate(_, _ int32) *dbus.Error {
	return h.Activate(0, 0)
}

func (h *sniHandler) ContextMenu(_, _ int32) *dbus.Error {
	return nil
}

func (h *sniHandler) Scroll(_ int32, _ string) *dbus.Error {
	return nil
}

type menuHandler struct {
	app *linuxTrayApp
}

func (m *menuHandler) itemProps(id int32) map[string]dbus.Variant {
	st := m.app.currentStatus()
	updateEnabled := st == nil || st.AutoUpdateEnabled
	switch id {
	case 0:
		return map[string]dbus.Variant{
			"children-display": dbus.MakeVariant("submenu"),
		}
	case linuxMenuStatusID:
		return map[string]dbus.Variant{
			"label":   dbus.MakeVariant(trayStatusHeader(st)),
			"enabled": dbus.MakeVariant(false),
			"visible": dbus.MakeVariant(true),
		}
	case linuxMenuSepID:
		return map[string]dbus.Variant{
			"type":    dbus.MakeVariant("separator"),
			"visible": dbus.MakeVariant(true),
		}
	case linuxMenuOpenUIID:
		return map[string]dbus.Variant{
			"label":   dbus.MakeVariant("Open Activity & Status"),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}
	case linuxMenuSyncNowID:
		return map[string]dbus.Variant{
			"label":   dbus.MakeVariant("Sync Now"),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}
	case linuxMenuCheckUpdateID:
		return map[string]dbus.Variant{
			"label":   dbus.MakeVariant("Check for Updates"),
			"enabled": dbus.MakeVariant(updateEnabled),
			"visible": dbus.MakeVariant(true),
		}
	default:
		return map[string]dbus.Variant{}
	}
}

func (m *menuHandler) GetLayout(parentID int32, _ int32, _ []string) (uint32, dbusMenuLayout, *dbus.Error) {
	m.app.mu.RLock()
	rev := m.app.revision
	m.app.mu.RUnlock()

	if parentID != 0 {
		return rev, dbusMenuLayout{ID: parentID, Props: m.itemProps(parentID)}, nil
	}
	ids := []int32{
		linuxMenuStatusID,
		linuxMenuSepID,
		linuxMenuOpenUIID,
		linuxMenuSyncNowID,
		linuxMenuCheckUpdateID,
	}
	children := make([]dbus.Variant, 0, len(ids))
	for _, id := range ids {
		children = append(children, dbus.MakeVariant(dbusMenuLayout{
			ID:    id,
			Props: m.itemProps(id),
		}))
	}
	return rev, dbusMenuLayout{
		ID:       0,
		Props:    m.itemProps(0),
		Children: children,
	}, nil
}

func (m *menuHandler) GetGroupProperties(ids []int32, _ []string) ([]dbusMenuPropGroup, *dbus.Error) {
	out := make([]dbusMenuPropGroup, 0, len(ids))
	for _, id := range ids {
		out = append(out, dbusMenuPropGroup{
			ID:    id,
			Props: m.itemProps(id),
		})
	}
	return out, nil
}

func (m *menuHandler) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	props := m.itemProps(id)
	if v, ok := props[name]; ok {
		return v, nil
	}
	return dbus.MakeVariant(""), nil
}

func (m *menuHandler) AboutToShow(_ int32) (bool, *dbus.Error) {
	return false, nil
}

func (m *menuHandler) Event(id int32, eventID string, _ dbus.Variant, _ uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	switch id {
	case linuxMenuOpenUIID:
		go func() {
			// Ignore browser open error on asynchronous menu click because tray runs without interactive stderr.
			_ = m.app.launcher.Open(m.app.client)
		}()
	case linuxMenuSyncNowID:
		go func() {
			reqCtx, cancel := context.WithTimeout(m.app.baseCtx(), 45*time.Second)
			defer cancel()
			// Ignore control call error because refreshStatusAsync updates the tray indicator immediately after.
			_, _ = m.app.client.Do(reqCtx, ControlRequest{Action: ActionSyncNow})
			m.app.refreshStatusAsync()
		}()
	case linuxMenuCheckUpdateID:
		go func() {
			reqCtx, cancel := context.WithTimeout(m.app.baseCtx(), 60*time.Second)
			defer cancel()
			// Ignore control call error because refreshStatusAsync updates the tray indicator immediately after.
			_, _ = m.app.client.Do(reqCtx, ControlRequest{Action: ActionTriggerUpdate})
			m.app.refreshStatusAsync()
		}()
	}
	return nil
}
