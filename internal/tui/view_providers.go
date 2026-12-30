package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m model) handleProvidersKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up":
		if m.providerCursor > 0 {
			m.providerCursor--
		}
	case "down":
		if m.providerCursor < len(m.providers)-1 {
			m.providerCursor++
		}
	case "t", " ", "enter":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.providerCursor]
		if !p.Editable {
			return m.setNotice("catalog editing requires SQLite persistence", true), nil
		}
		nextEnabled := !p.Enabled
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.backend.ToggleProvider(ctx, p.ID, nextEnabled); err != nil {
				return actionMsg{err: err, reload: tabProviders}
			}
			state := "disabled"
			if nextEnabled {
				state = "enabled"
			}
			return actionMsg{notice: fmt.Sprintf("%s %s", p.ID, state), reload: tabProviders}
		}
	case "k":
		if len(m.providers) == 0 {
			return m, nil
		}
		p := m.providers[m.providerCursor]
		if !p.CredentialEditable {
			return m.setNotice("credential editing requires encrypted SQLite storage", true), nil
		}
		m.prompt = promptAPIKey
		m.promptTarget = p.ID
		m.promptBuf = ""
	}
	return m, nil
}

func (m model) renderProviders() string {
	if len(m.providers) == 0 {
		return styleMuted.Render("  No providers configured.")
	}
	rows := []string{
		styleSub.Render(fmt.Sprintf("  %-18s %-10s %-9s %-10s %-14s %s", "PROVIDER", "PROTOCOL", "ENABLED", "API KEY", "OAUTH", "BASE URL")),
	}
	for i, p := range m.providers {
		enabled := "off"
		if p.Enabled {
			enabled = "on"
		}
		apiKey := "missing"
		if p.HasAPIKey {
			apiKey = "set"
		}
		oauth := "-"
		if p.OAuthAvailable {
			oauth = "disconnected"
			if p.OAuthConnected {
				oauth = "connected"
			}
		}
		line := fmt.Sprintf("  %-18s %-10s %-9s %-10s %-14s %s",
			truncate(p.ID, 18),
			p.Protocol,
			enabled,
			apiKey,
			oauth,
			truncate(p.BaseURL, 40),
		)
		if i == m.providerCursor {
			rows = append(rows, styleRowSelected.Render(line))
		} else if !p.Enabled {
			rows = append(rows, styleMuted.Render(line))
		} else {
			rows = append(rows, styleText.Render(line))
		}
	}
	return strings.Join(rows, "\n")
}
