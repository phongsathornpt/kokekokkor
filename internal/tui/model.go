package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
)

// ExitAction describes why the TUI program exited.
type ExitAction int

const (
	ActionQuit ExitAction = iota
	ActionHideToTray
)

// Options configures Run.
type Options struct {
	Backend   Backend
	OpenWebUI func(url string)
}

// RunResult is returned when Run completes.
type RunResult struct {
	Action ExitAction
}

// Run launches the Bubble Tea alt-screen TUI until the user quits or hides to tray.
func Run(ctx context.Context, opts Options) (RunResult, error) {
	if opts.Backend == nil {
		return RunResult{Action: ActionQuit}, fmt.Errorf("TUI backend is required")
	}
	m := newModel(opts)
	program := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx))
	finalModel, err := program.Run()
	if err != nil {
		return RunResult{Action: ActionQuit}, err
	}
	fm, ok := finalModel.(model)
	if !ok {
		return RunResult{Action: ActionQuit}, nil
	}
	return RunResult{Action: fm.exitAction}, nil
}

type tabID int

const (
	tabOverview tabID = iota
	tabLogs
	tabProviders
	tabRoutes
	tabMITM
)

var tabNames = []string{"Overview", "Logs", "Providers", "Routes", "MITM"}

type promptMode int

const (
	promptNone promptMode = iota
	promptLogQuery
	promptAPIKey
	promptRouteModel
	promptRouteTargets
)

type (
	tickMsg     time.Time
	overviewMsg struct {
		data dto.CLIOverview
		err  error
	}
	logsMsg struct {
		data dto.CLILogsResponse
		err  error
	}
	providersMsg struct {
		data []dto.CLIProvider
		err  error
	}
	routesMsg struct {
		data dto.CLIRoutesResponse
		err  error
	}
	mitmMsg struct {
		data dto.CLIMITMStatus
		err  error
	}
	actionMsg struct {
		notice string
		err    error
		reload tabID
	}
)

type model struct {
	backend   Backend
	openWebUI func(url string)

	width      int
	height     int
	activeTab  tabID
	exitAction ExitAction

	overview  dto.CLIOverview
	logs      dto.CLILogsResponse
	providers []dto.CLIProvider
	routes    dto.CLIRoutesResponse
	mitm      dto.CLIMITMStatus

	logCursor      int
	logStatusIdx   int
	logQuery       string
	logShowDetail  bool
	providerCursor int
	routeCursor    int
	mitmCursor     int

	prompt       promptMode
	promptBuf    string
	promptTarget string // provider ID or route model during multi-step input

	notice    string
	noticeErr bool
	noticeAt  time.Time
}

var logStatusFilters = []string{"", "success", "error", "pending"}

func newModel(opts Options) model {
	return model{
		backend:   opts.Backend,
		openWebUI: opts.OpenWebUI,
		width:     100,
		height:    30,
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(
		m.cmdLoadOverview(),
		m.cmdLoadLogs(),
		m.cmdLoadProviders(),
		m.cmdLoadRoutes(),
		m.cmdLoadMITM(),
		scheduleTick(),
	)
}

func scheduleTick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func (m model) cmdLoadOverview() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		data, err := m.backend.Overview(ctx)
		return overviewMsg{data: data, err: err}
	}
}

func (m model) cmdLoadLogs() tea.Cmd {
	status := logStatusFilters[m.logStatusIdx]
	query := m.logQuery
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		data, err := m.backend.Logs(ctx, status, query, 100)
		return logsMsg{data: data, err: err}
	}
}

func (m model) cmdLoadProviders() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		data, err := m.backend.Providers(ctx)
		return providersMsg{data: data, err: err}
	}
}

func (m model) cmdLoadRoutes() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		data, err := m.backend.Routes(ctx)
		return routesMsg{data: data, err: err}
	}
}

func (m model) cmdLoadMITM() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		data, err := m.backend.MITMStatus(ctx)
		return mitmMsg{data: data, err: err}
	}
}

func (m model) setNotice(msg string, isErr bool) model {
	m.notice = msg
	m.noticeErr = isErr
	m.noticeAt = time.Now()
	return m
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil
	case tickMsg:
		if !m.noticeAt.IsZero() && time.Since(m.noticeAt) > 5*time.Second {
			m.notice = ""
			m.noticeErr = false
		}
		cmds := []tea.Cmd{scheduleTick(), m.cmdLoadOverview()}
		if m.activeTab == tabLogs {
			cmds = append(cmds, m.cmdLoadLogs())
		}
		return m, tea.Batch(cmds...)
	case overviewMsg:
		if msg.err != nil {
			m = m.setNotice("overview: "+msg.err.Error(), true)
		} else {
			m.overview = msg.data
		}
		return m, nil
	case logsMsg:
		if msg.err != nil {
			m = m.setNotice("logs: "+msg.err.Error(), true)
		} else {
			m.logs = msg.data
			m.logCursor = clampCursor(m.logCursor, len(m.logs.Entries))
		}
		return m, nil
	case providersMsg:
		if msg.err != nil {
			m = m.setNotice("providers: "+msg.err.Error(), true)
		} else {
			m.providers = msg.data
			m.providerCursor = clampCursor(m.providerCursor, len(m.providers))
		}
		return m, nil
	case routesMsg:
		if msg.err != nil {
			m = m.setNotice("routes: "+msg.err.Error(), true)
		} else {
			m.routes = msg.data
			m.routeCursor = clampCursor(m.routeCursor, len(m.routes.Routes))
		}
		return m, nil
	case mitmMsg:
		if msg.err != nil {
			m = m.setNotice("mitm: "+msg.err.Error(), true)
		} else {
			m.mitm = msg.data
			m.mitmCursor = clampCursor(m.mitmCursor, len(m.mitm.Tools))
		}
		return m, nil
	case actionMsg:
		if msg.err != nil {
			m = m.setNotice(msg.err.Error(), true)
		} else if msg.notice != "" {
			m = m.setNotice(msg.notice, false)
		}
		return m, m.reloadTab(msg.reload)
	case tea.KeyMsg:
		if m.prompt != promptNone {
			return m.handlePromptKey(msg)
		}
		return m.handleNormalKey(msg)
	}
	return m, nil
}

func (m model) reloadTab(tab tabID) tea.Cmd {
	switch tab {
	case tabLogs:
		return m.cmdLoadLogs()
	case tabProviders:
		return tea.Batch(m.cmdLoadProviders(), m.cmdLoadOverview())
	case tabRoutes:
		return tea.Batch(m.cmdLoadRoutes(), m.cmdLoadOverview())
	case tabMITM:
		return tea.Batch(m.cmdLoadMITM(), m.cmdLoadOverview())
	default:
		return m.cmdLoadOverview()
	}
}

func (m model) handlePromptKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.prompt = promptNone
		m.promptBuf = ""
		m.promptTarget = ""
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		if len(m.promptBuf) > 0 {
			r := []rune(m.promptBuf)
			m.promptBuf = string(r[:len(r)-1])
		}
		return m, nil
	case tea.KeyEnter:
		value := strings.TrimSpace(m.promptBuf)
		mode := m.prompt
		target := m.promptTarget
		m.prompt = promptNone
		m.promptBuf = ""
		m.promptTarget = ""
		switch mode {
		case promptLogQuery:
			m.logQuery = value
			m.logCursor = 0
			return m, m.cmdLoadLogs()
		case promptAPIKey:
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := m.backend.SetAPIKey(ctx, target, value); err != nil {
					return actionMsg{err: err, reload: tabProviders}
				}
				label := "updated API key for " + target
				if value == "" {
					label = "cleared API key for " + target
				}
				return actionMsg{notice: label, reload: tabProviders}
			}
		case promptRouteModel:
			if value == "" {
				return m.setNotice("model name is required", true), nil
			}
			m.prompt = promptRouteTargets
			m.promptTarget = value
			m.promptBuf = ""
			return m, nil
		case promptRouteTargets:
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := m.backend.SetRoute(ctx, target, value); err != nil {
					return actionMsg{err: err, reload: tabRoutes}
				}
				return actionMsg{notice: "saved route " + target, reload: tabRoutes}
			}
		}
		return m, nil
	case tea.KeyRunes:
		m.promptBuf += string(msg.Runes)
		return m, nil
	}
	return m, nil
}

func (m model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c", "q":
		m.exitAction = ActionQuit
		return m, tea.Quit
	case "h":
		if m.backend.CanHideToTray() {
			m.exitAction = ActionHideToTray
			return m, tea.Quit
		}
		m = m.setNotice("hide to tray is only available in local mode", true)
		return m, nil
	case "w":
		adminURL := m.backend.AdminURL()
		if adminURL == "" {
			m = m.setNotice("admin web UI is disabled in headless mode", true)
			return m, nil
		}
		if m.openWebUI != nil {
			m.openWebUI(adminURL)
		}
		m = m.setNotice("opened "+adminURL, false)
		return m, nil
	case "1":
		m.activeTab = tabOverview
		return m, m.cmdLoadOverview()
	case "2":
		m.activeTab = tabLogs
		return m, m.cmdLoadLogs()
	case "3":
		m.activeTab = tabProviders
		return m, m.cmdLoadProviders()
	case "4":
		m.activeTab = tabRoutes
		return m, m.cmdLoadRoutes()
	case "5":
		m.activeTab = tabMITM
		return m, m.cmdLoadMITM()
	case "tab", "right", "l":
		m.activeTab = (m.activeTab + 1) % tabID(len(tabNames))
		return m, m.reloadTab(m.activeTab)
	case "shift+tab", "left":
		m.activeTab = (m.activeTab + tabID(len(tabNames)) - 1) % tabID(len(tabNames))
		return m, m.reloadTab(m.activeTab)
	case "r":
		return m, m.reloadTab(m.activeTab)
	}

	switch m.activeTab {
	case tabLogs:
		return m.handleLogsKey(msg)
	case tabProviders:
		return m.handleProvidersKey(msg)
	case tabRoutes:
		return m.handleRoutesKey(msg)
	case tabMITM:
		return m.handleMITMKey(msg)
	}
	return m, nil
}

func (m model) View() string {
	var b strings.Builder
	b.WriteString(m.renderHeader())
	b.WriteString("\n")
	b.WriteString(m.renderTabs())
	b.WriteString("\n\n")

	switch m.activeTab {
	case tabOverview:
		b.WriteString(m.renderOverview())
	case tabLogs:
		b.WriteString(m.renderLogs())
	case tabProviders:
		b.WriteString(m.renderProviders())
	case tabRoutes:
		b.WriteString(m.renderRoutes())
	case tabMITM:
		b.WriteString(m.renderMITM())
	}

	if m.prompt != promptNone {
		b.WriteString("\n\n")
		b.WriteString(m.renderPrompt())
	}
	b.WriteString("\n\n")
	b.WriteString(m.renderFooter())
	return b.String()
}

func (m model) renderHeader() string {
	badge := styleBadgeReady.Render("READY")
	if !m.overview.Ready && m.overview.Version != "" {
		badge = styleBadgeError.Render("NOT READY")
	}
	mode := styleBadgeMode.Render(strings.ToUpper(m.backend.Mode()))
	left := lipgloss.JoinHorizontal(lipgloss.Center,
		styleBrand.Render("✳ "),
		styleTitle.Render("kokekokkor"),
		styleMuted.Render(" "+m.overview.Version),
		"  ",
		badge,
		" ",
		mode,
	)
	right := styleSub.Render(m.backend.BaseURL())
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 2 {
		gap = 2
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m model) renderTabs() string {
	parts := make([]string, 0, len(tabNames))
	for i, name := range tabNames {
		label := fmt.Sprintf("%d %s", i+1, name)
		if tabID(i) == m.activeTab {
			parts = append(parts, styleTabActive.Render(label))
		} else {
			parts = append(parts, styleTabIdle.Render(label))
		}
	}
	return strings.Join(parts, " ")
}

func (m model) renderPrompt() string {
	var title, display string
	switch m.prompt {
	case promptLogQuery:
		title = "Filter logs (Enter to apply, Esc to cancel): "
		display = m.promptBuf
	case promptAPIKey:
		title = fmt.Sprintf("API key for %s (empty clears, Esc cancels): ", m.promptTarget)
		display = strings.Repeat("•", len([]rune(m.promptBuf)))
	case promptRouteModel:
		title = "New route model name: "
		display = m.promptBuf
	case promptRouteTargets:
		title = fmt.Sprintf("Targets for %s (provider[:model], ...): ", m.promptTarget)
		display = m.promptBuf
	}
	return styleCard.Render(styleKey.Render(title) + styleText.Render(display+"▌"))
}

func (m model) renderFooter() string {
	hints := "1-5 tabs • r refresh • w web ui • q quit"
	if m.backend.CanHideToTray() {
		hints = "1-5 tabs • r refresh • w web ui • h hide to tray • q quit"
	}
	switch m.activeTab {
	case tabLogs:
		hints = "↑/↓ select • enter detail • f status • / search • " + hints
	case tabProviders:
		hints = "↑/↓ select • t toggle • k set key • " + hints
	case tabRoutes:
		hints = "↑/↓ select • a add • e edit • d delete • " + hints
	case tabMITM:
		hints = "↑/↓ select • s start/stop • c trust cert • enter toggle DNS • " + hints
	}
	if m.notice != "" {
		toast := styleOK.Render("● " + m.notice)
		if m.noticeErr {
			toast = styleErr.Render("✖ " + m.notice)
		}
		return toast + "\n" + styleMuted.Render(hints)
	}
	return styleMuted.Render(hints)
}

func clampCursor(cursor, total int) int {
	if total <= 0 {
		return 0
	}
	if cursor >= total {
		return total - 1
	}
	if cursor < 0 {
		return 0
	}
	return cursor
}

func truncate(s string, max int) string {
	if max <= 3 || len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatUptime(secs int64) string {
	d := time.Duration(secs) * time.Second
	if d < time.Minute {
		return fmt.Sprintf("%ds", secs)
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}
