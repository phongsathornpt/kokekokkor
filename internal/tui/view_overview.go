package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func (m model) renderOverview() string {
	ov := m.overview
	statusText := styleOK.Render("Ready")
	if !ov.Ready {
		statusText = styleErr.Render("Not Ready")
	}
	mitmText := styleMuted.Render("Not configured")
	if ov.MITMConfigured {
		if ov.MITMRunning {
			mitmText = styleOK.Render("Running")
		} else {
			mitmText = styleWarn.Render("Stopped")
		}
		if ov.MITMCertTrust {
			mitmText += styleOK.Render(" • Cert Trusted")
		} else {
			mitmText += styleWarn.Render(" • Cert Untrusted")
		}
	}

	adminLine := styleMuted.Render("Disabled (headless)")
	if m.backend.AdminURL() != "" {
		adminLine = styleText.Render(m.backend.AdminURL())
	}

	cardWidth := m.width/2 - 4
	if cardWidth < 34 {
		cardWidth = 34
	}
	gwCard := styleCard.Width(cardWidth).Render(strings.Join([]string{
		styleTitle.Render("Gateway"),
		fmt.Sprintf("%-12s %s", styleSub.Render("Status:"), statusText),
		fmt.Sprintf("%-12s %s", styleSub.Render("Listen:"), styleText.Render(ov.ListenAddr)),
		fmt.Sprintf("%-12s %s", styleSub.Render("Admin UI:"), adminLine),
		fmt.Sprintf("%-12s %s", styleSub.Render("Uptime:"), styleText.Render(formatUptime(ov.UptimeSeconds))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Providers:"), styleText.Render(fmt.Sprintf("%d", ov.ProviderCount))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Routes:"), styleText.Render(fmt.Sprintf("%d", ov.RouteCount))),
		fmt.Sprintf("%-12s %s", styleSub.Render("MITM:"), mitmText),
	}, "\n"))

	statsCard := styleCard.Width(cardWidth).Render(strings.Join([]string{
		styleTitle.Render("Traffic (Live Ring)"),
		fmt.Sprintf("%-12s %s", styleSub.Render("Total:"), styleText.Render(fmt.Sprintf("%d", ov.TotalRequests))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Success:"), styleOK.Render(fmt.Sprintf("%d", ov.SuccessCount))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Errors:"), styleErr.Render(fmt.Sprintf("%d", ov.ErrorCount))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Pending:"), styleWarn.Render(fmt.Sprintf("%d", ov.PendingCount))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Avg Latency:"), styleText.Render(fmt.Sprintf("%d ms", ov.AvgDurationMS))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Transferred:"), styleText.Render(formatBytes(ov.TotalBytes))),
		fmt.Sprintf("%-12s %s", styleSub.Render("Mode:"), styleAccent.Render(strings.ToUpper(m.backend.Mode()))),
	}, "\n"))

	quick := styleCard.Width(cardWidth*2 + 2).Render(strings.Join([]string{
		styleTitle.Render("Quick Actions"),
		fmt.Sprintf("%s Open Web UI   %s Hide to Tray   %s Live Logs   %s Quit",
			styleKey.Render("[w]"), styleKey.Render("[h]"), styleKey.Render("[2]"), styleKey.Render("[q]")),
	}, "\n"))

	top := lipgloss.JoinHorizontal(lipgloss.Top, gwCard, "  ", statsCard)
	return lipgloss.JoinVertical(lipgloss.Left, top, "", quick)
}
