package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m model) handleMITMKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.mitmCursor > 0 {
			m.mitmCursor--
		}
	case "down", "j":
		if m.mitmCursor < len(m.mitm.Tools)-1 {
			m.mitmCursor++
		}
	case "s":
		if !m.mitm.Configured {
			return m.setNotice("MITM is not configured", true), nil
		}
		action := "start"
		if m.mitm.Running {
			action = "stop"
		}
		return m, m.runMITMAction(action, "", "MITM "+action)
	case "c":
		if !m.mitm.Configured {
			return m.setNotice("MITM is not configured", true), nil
		}
		return m, m.runMITMAction("trust-cert", "", "trusted MITM Root CA")
	case "enter", " ":
		if !m.mitm.Configured || len(m.mitm.Tools) == 0 {
			return m, nil
		}
		tool := m.mitm.Tools[m.mitmCursor]
		action := "dns-enable"
		label := "enabled DNS for " + tool.Name
		if tool.DNSActive {
			action = "dns-disable"
			label = "disabled DNS for " + tool.Name
		}
		return m, m.runMITMAction(action, tool.ID, label)
	}
	return m, nil
}

func (m model) runMITMAction(action, tool, okMsg string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := m.backend.MITMAction(ctx, action, tool); err != nil {
			return actionMsg{err: err, reload: tabMITM}
		}
		return actionMsg{notice: okMsg, reload: tabMITM}
	}
}

func (m model) renderMITM() string {
	st := m.mitm
	if !st.Configured {
		return styleCard.Render(styleMuted.Render("MITM subsystem is not configured in this mode."))
	}
	runText := styleWarn.Render("Stopped")
	if st.Running {
		runText = styleOK.Render("Running")
	}
	certText := styleWarn.Render("Missing")
	if st.CertExists {
		if st.CertTrusted {
			certText = styleOK.Render("Trusted")
		} else {
			certText = styleWarn.Render("Untrusted")
		}
	}
	adminText := styleWarn.Render("No")
	if st.IsAdmin {
		adminText = styleOK.Render("Yes")
	}

	summary := styleCard.Render(strings.Join([]string{
		styleTitle.Render("Local MITM Proxy"),
		fmt.Sprintf("Server: %s   Listen: %s   Root CA: %s   Admin: %s",
			runText, styleText.Render(st.ListenAddr), certText, adminText),
		styleMuted.Render("Cert Path: " + st.CertPath),
	}, "\n"))

	if len(st.Tools) == 0 {
		return summary
	}
	rows := []string{
		styleSub.Render(fmt.Sprintf("  %-18s %-10s %s", "TOOL", "DNS", "HOSTS")),
	}
	for i, tool := range st.Tools {
		dns := "off"
		if tool.DNSActive {
			dns = "active"
		}
		line := fmt.Sprintf("  %-18s %-10s %s", tool.Name, dns, strings.Join(tool.Hosts, ", "))
		if i == m.mitmCursor {
			rows = append(rows, styleRowSelected.Render(line))
		} else if tool.DNSActive {
			rows = append(rows, styleOK.Render(line))
		} else {
			rows = append(rows, styleText.Render(line))
		}
	}
	return summary + "\n\n" + strings.Join(rows, "\n")
}
