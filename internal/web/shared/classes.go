package shared

// Catppuccin Mocha theme utilities for the admin UI. Every class string emitted
// by these helpers appears in rendered DOM, so the vendored Tailwind browser
// runtime compiles it without a build step.

const (
	EyebrowClass         = "text-[11px] font-semibold uppercase tracking-[0.16em] text-[#89b4fa]"
	FieldLabelClass      = "grid gap-[.35rem] text-[11px] font-medium text-[#a6adc8]"
	CodeChipClass        = "inline-flex items-center rounded-lg border border-[#313244] bg-[#11111b] px-[.55rem] py-[.24rem] font-mono text-[11px] leading-[1.35] text-[#bac2de] [overflow-wrap:anywhere]"
	BrandMarkClass       = "inline-flex items-center justify-center border border-[#89b4fa]/30 bg-[radial-gradient(circle_at_30%_20%,rgba(137,180,250,0.35),rgba(24,24,37,0.9))] text-[#89b4fa] shadow-[inset_0_1px_0_rgba(205,214,244,0.08)]"
	EmptyStateClass      = "rounded-xl border border-dashed border-[#45475a] p-6 text-center text-sm text-[#a6adc8]"
	EmptyStateSmallClass = "rounded-lg border border-dashed border-[#45475a]/70 px-2.5 py-2 text-[11px] text-[#9399b2]"
	InputClass           = "min-w-0 w-full rounded-[10px] border border-[#313244] bg-[#11111b] px-3 py-[.55rem] text-[13px] leading-[1.35] text-[#cdd6f4] transition-[border-color,box-shadow,background-color] duration-150 placeholder:text-[#7f849c] hover:border-[#45475a] focus:border-[#89b4fa] focus:outline-none focus:ring-[3px] focus:ring-[#89b4fa]/20"
	SpinnerClass         = "htmx-indicator hidden h-3 w-3 animate-spin rounded-full border-2 border-[#45475a] border-t-[#89b4fa] [&.htmx-request]:inline-flex [.htmx-request_&]:inline-flex motion-reduce:animate-none"
	BodyClass            = "min-h-[100dvh] bg-[#11111b] bg-[radial-gradient(ellipse_65%_40%_at_18%_-8%,rgba(137,180,250,0.10),transparent_62%)] text-[#cdd6f4] antialiased selection:bg-[#89b4fa]/30 selection:text-[#cdd6f4]"
)

// Tone picks between two class/tone tokens based on a condition.
func Tone(ok bool, on, off string) string {
	if ok {
		return on
	}
	return off
}

// FieldInputClass appends layout/font utilities to the shared form input style.
func FieldInputClass(extra string) string {
	if extra == "" {
		return InputClass
	}
	return InputClass + " " + extra
}

// PanelClass returns the shared panel surface; interactive adds hover lift.
func PanelClass(interactive bool, extra string) string {
	base := "min-w-0 rounded-2xl border border-[#313244] bg-[#1e1e2e] bg-gradient-to-b from-[#313244]/40 to-[#1e1e2e] shadow-[inset_0_1px_0_rgba(205,214,244,0.04)]"
	if interactive {
		base += " transition-[border-color,transform,background-color] duration-200 hover:-translate-y-px hover:border-[#45475a]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// ButtonClass returns shared button styling for a variant.
func ButtonClass(variant, extra string) string {
	base := "inline-flex items-center justify-center gap-[.45rem] rounded-[10px] border px-[.85rem] py-[.55rem] text-xs leading-[1.1] font-semibold whitespace-nowrap transition-[background-color,border-color,color,transform,box-shadow] duration-150 active:scale-[.985] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[#89b4fa]/55 motion-reduce:transition-none"
	switch variant {
	case "primary":
		base += " border-[#89b4fa] bg-gradient-to-b from-[#89b4fa] to-[#74c7ec] text-[#11111b] shadow-[0_8px_20px_-10px_rgba(137,180,250,0.55)] hover:border-[#b4befe] hover:from-[#b4befe] hover:to-[#89b4fa] hover:text-[#11111b]"
	case "light":
		base += " border-[#b4befe] bg-[#b4befe] text-[#11111b] hover:border-[#cdd6f4] hover:bg-[#cdd6f4] hover:text-[#11111b]"
	case "danger":
		base += " border-[#f38ba8]/40 bg-[#f38ba8]/10 text-[#f38ba8] hover:border-[#f38ba8]/60 hover:bg-[#f38ba8]/15 hover:text-[#eba0ac]"
	case "danger-soft":
		base += " border-[#f38ba8]/25 bg-[#f38ba8]/5 text-[#f38ba8]/90 hover:border-[#f38ba8]/50 hover:bg-[#f38ba8]/10 hover:text-[#f38ba8]"
	case "danger-ghost":
		base += " border-transparent bg-transparent text-[#f38ba8]/75 hover:border-transparent hover:bg-[#f38ba8]/10 hover:text-[#f38ba8]"
	case "ghost":
		base += " border-transparent bg-transparent text-[#a6adc8] hover:border-transparent hover:bg-[#313244]/70 hover:text-[#cdd6f4]"
	default:
		base += " border-[#313244] bg-[#181825] text-[#bac2de] hover:border-[#45475a] hover:bg-[#313244] hover:text-[#cdd6f4]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// PillClass returns the shared pill/badge surface.
func PillClass(extra string) string {
	base := "inline-flex items-center gap-[.4rem] rounded-full border border-[#313244] bg-[#181825]/85 px-[.65rem] py-[.28rem] font-mono text-[11px] leading-[1.2] text-[#bac2de]"
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// DotClass returns the shared status dot for a tone (ok, warn, else muted).
func DotClass(tone, extra string) string {
	base := "h-2 w-2 flex-none rounded-full"
	switch tone {
	case "ok":
		base += " bg-[#a6e3a1] shadow-[0_0_8px_rgba(166,227,161,0.45)]"
	case "warn":
		base += " bg-[#f9e2af] shadow-[0_0_8px_rgba(249,226,175,0.4)]"
	default:
		base += " bg-[#585b70]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// NavLinkClass returns the sidebar/mobile navigation link style.
func NavLinkClass(active bool) string {
	base := "flex items-center gap-[.6rem] rounded-[10px] px-[.65rem] py-2 text-xs font-medium transition-colors duration-150"
	if active {
		return base + " bg-gradient-to-r from-[#89b4fa]/15 to-[#89b4fa]/5 text-[#cdd6f4] shadow-[inset_0_0_0_1px_rgba(137,180,250,0.25)]"
	}
	return base + " text-[#a6adc8] hover:bg-[#313244]/60 hover:text-[#cdd6f4]"
}

// NavIconClass returns the nav icon color/opacity for active state.
func NavIconClass(active bool) string {
	if active {
		return "h-[15px] w-[15px] flex-none text-[#89b4fa] opacity-100"
	}
	return "h-[15px] w-[15px] flex-none opacity-75"
}

// NavCountClass returns the nav badge count style.
func NavCountClass(active bool) string {
	if active {
		return "ml-auto font-mono text-[11px] text-[#b4befe]"
	}
	return "ml-auto font-mono text-[11px] text-[#9399b2]"
}

// PageBodyClass is used by the full-page login layout as well.
func PageBodyClass() string {
	return BodyClass
}
