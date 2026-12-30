package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m model) handleRoutesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.routeCursor > 0 {
			m.routeCursor--
		}
	case "down", "j":
		if m.routeCursor < len(m.routes.Routes)-1 {
			m.routeCursor++
		}
	case "a":
		if !m.routes.Editable {
			return m.setNotice("route editing requires SQLite persistence", true), nil
		}
		m.prompt = promptRouteModel
		m.promptBuf = ""
		m.promptTarget = ""
	case "e", "enter":
		if len(m.routes.Routes) == 0 {
			return m, nil
		}
		r := m.routes.Routes[m.routeCursor]
		if !r.Editable {
			return m.setNotice("route editing requires SQLite persistence", true), nil
		}
		m.prompt = promptRouteTargets
		m.promptTarget = r.Model
		m.promptBuf = r.TargetSpec
	case "d":
		if len(m.routes.Routes) == 0 {
			return m, nil
		}
		r := m.routes.Routes[m.routeCursor]
		if !r.Editable {
			return m.setNotice("route editing requires SQLite persistence", true), nil
		}
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.backend.DeleteRoute(ctx, r.Model); err != nil {
				return actionMsg{err: err, reload: tabRoutes}
			}
			return actionMsg{notice: "deleted route " + r.Model, reload: tabRoutes}
		}
	}
	return m, nil
}

func (m model) renderRoutes() string {
	var defParts []string
	for _, d := range m.routes.Defaults {
		val := d.ProviderID
		if val == "" {
			val = "-"
		}
		defParts = append(defParts, fmt.Sprintf("%s=%s", d.Protocol, val))
	}
	header := styleSub.Render("Defaults: " + strings.Join(defParts, "   "))

	if len(m.routes.Routes) == 0 {
		return header + "\n\n" + styleMuted.Render("  No explicit model routes configured. Press [a] to add one.")
	}
	rows := []string{
		styleSub.Render(fmt.Sprintf("  %-28s %s", "MODEL", "TARGETS (FALLBACK ORDER)")),
	}
	for i, r := range m.routes.Routes {
		line := fmt.Sprintf("  %-28s %s", truncate(r.Model, 28), r.TargetSpec)
		if i == m.routeCursor {
			rows = append(rows, styleRowSelected.Render(line))
		} else {
			rows = append(rows, styleText.Render(line))
		}
	}
	return header + "\n\n" + strings.Join(rows, "\n")
}
