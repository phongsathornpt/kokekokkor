package tui

import "github.com/charmbracelet/lipgloss"

// Adaptive palette aligned with the admin web UI (Catppuccin Latte light /
// Mocha dark) so text and badges stay legible on both light and dark terminals.
var (
	colorBlue     = lipgloss.AdaptiveColor{Light: "#184fc0", Dark: "#89b4fa"}
	colorCyan     = lipgloss.AdaptiveColor{Light: "#0b6278", Dark: "#74c7ec"}
	colorGreen    = lipgloss.AdaptiveColor{Light: "#0f6327", Dark: "#a6e3a1"}
	colorYellow   = lipgloss.AdaptiveColor{Light: "#7a4a0a", Dark: "#f9e2af"}
	colorRed      = lipgloss.AdaptiveColor{Light: "#9a1b10", Dark: "#f38ba8"}
	colorLavender = lipgloss.AdaptiveColor{Light: "#394bbf", Dark: "#b4befe"}
	colorText     = lipgloss.AdaptiveColor{Light: "#36394e", Dark: "#cdd6f4"}
	colorSubtext  = lipgloss.AdaptiveColor{Light: "#454860", Dark: "#a6adc8"}
	colorMuted    = lipgloss.AdaptiveColor{Light: "#53566c", Dark: "#969cb5"}
	colorSurface  = lipgloss.AdaptiveColor{Light: "#ccd0da", Dark: "#313244"}
	colorBorder   = lipgloss.AdaptiveColor{Light: "#75788c", Dark: "#6c7086"}
	colorOnAccent = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#181825"}

	styleTitle = lipgloss.NewStyle().Bold(true).Foreground(colorBlue)
	styleBrand = lipgloss.NewStyle().Bold(true).Foreground(colorCyan)
	styleSub   = lipgloss.NewStyle().Foreground(colorSubtext)
	styleMuted = lipgloss.NewStyle().Foreground(colorMuted)
	styleText  = lipgloss.NewStyle().Foreground(colorText)

	styleBadgeReady = lipgloss.NewStyle().Bold(true).Foreground(colorOnAccent).Background(colorGreen).Padding(0, 1)
	styleBadgeError = lipgloss.NewStyle().Bold(true).Foreground(colorOnAccent).Background(colorRed).Padding(0, 1)
	styleBadgeMode  = lipgloss.NewStyle().Bold(true).Foreground(colorBlue).Border(lipgloss.RoundedBorder()).BorderForeground(colorBorder).Padding(0, 1)

	styleTabActive = lipgloss.NewStyle().Bold(true).Foreground(colorOnAccent).Background(colorBlue).Padding(0, 1)
	styleTabIdle   = lipgloss.NewStyle().Foreground(colorSubtext).Padding(0, 1)

	styleCard = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1)

	styleRowSelected = lipgloss.NewStyle().Bold(true).Foreground(colorText).Background(colorSurface)
	styleOK          = lipgloss.NewStyle().Foreground(colorGreen)
	styleWarn        = lipgloss.NewStyle().Foreground(colorYellow)
	styleErr         = lipgloss.NewStyle().Foreground(colorRed)
	styleAccent      = lipgloss.NewStyle().Foreground(colorLavender)
	styleKey         = lipgloss.NewStyle().Bold(true).Foreground(colorCyan)
)
