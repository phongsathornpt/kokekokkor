package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m model) handleLogsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.logCursor > 0 {
			m.logCursor--
		}
	case "down", "j":
		if m.logCursor < len(m.logs.Entries)-1 {
			m.logCursor++
		}
	case "enter":
		if len(m.logs.Entries) > 0 {
			m.logShowDetail = !m.logShowDetail
		}
	case "f":
		m.logStatusIdx = (m.logStatusIdx + 1) % len(logStatusFilters)
		m.logCursor = 0
		return m, m.cmdLoadLogs()
	case "/":
		m.prompt = promptLogQuery
		m.promptBuf = m.logQuery
	}
	return m, nil
}

func (m model) renderLogs() string {
	statusLabel := logStatusFilters[m.logStatusIdx]
	if statusLabel == "" {
		statusLabel = "all"
	}
	filterBar := styleSub.Render(fmt.Sprintf("Status: %s   Search: %q   Entries: %d", statusLabel, m.logQuery, len(m.logs.Entries)))

	if len(m.logs.Entries) == 0 {
		return filterBar + "\n\n" + styleMuted.Render("  No matching requests yet.")
	}

	var rows []string
	rows = append(rows, styleSub.Render(fmt.Sprintf("  %-8s %-6s %-22s %-14s %-16s %6s %8s", "TIME", "CODE", "ENDPOINT", "MODEL", "PROVIDER", "MS", "BYTES")))
	maxRows := m.height - 12
	if m.logShowDetail {
		maxRows -= 6
	}
	if maxRows < 4 {
		maxRows = 4
	}
	start := 0
	if m.logCursor >= maxRows {
		start = m.logCursor - maxRows + 1
	}
	end := start + maxRows
	if end > len(m.logs.Entries) {
		end = len(m.logs.Entries)
	}
	for i := start; i < end; i++ {
		e := m.logs.Entries[i]
		code := fmt.Sprintf("%d", e.StatusCode)
		if e.StatusCode == 0 {
			code = "..."
		}
		line := fmt.Sprintf("  %-8s %-6s %-22s %-14s %-16s %6d %8s",
			e.Timestamp.Local().Format("15:04:05"),
			code,
			truncate(e.Endpoint, 22),
			truncate(e.Model, 14),
			truncate(e.ProviderID, 16),
			e.DurationMS,
			formatBytes(e.Bytes),
		)
		if i == m.logCursor {
			rows = append(rows, styleRowSelected.Render(line))
		} else {
			switch e.Status {
			case "error":
				rows = append(rows, styleErr.Render(line))
			case "pending":
				rows = append(rows, styleWarn.Render(line))
			default:
				rows = append(rows, styleText.Render(line))
			}
		}
	}

	out := filterBar + "\n" + strings.Join(rows, "\n")
	if m.logShowDetail && m.logCursor < len(m.logs.Entries) {
		e := m.logs.Entries[m.logCursor]
		detail := []string{
			styleTitle.Render("Request Detail"),
			fmt.Sprintf("ID: %s  Method: %s  Protocol: %s  Stream: %t  Source: %s", e.ID, e.Method, e.Protocol, e.Stream, e.Source),
			fmt.Sprintf("Endpoint: %s  Upstream: %s (%s)  Model: %s", e.Endpoint, e.ProviderID, e.ProviderProtocol, e.UpstreamModel),
		}
		if e.Error != "" {
			detail = append(detail, styleErr.Render("Error: "+e.Error))
		}
		out += "\n\n" + styleCard.Render(strings.Join(detail, "\n"))
	}
	return out
}
