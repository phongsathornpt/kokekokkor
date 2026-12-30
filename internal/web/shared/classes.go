package shared

import "strings"

// Catppuccin theme utilities for the admin UI. Every class string emitted by
// these helpers appears in rendered DOM, so the vendored Tailwind browser
// runtime compiles it without a build step.

const (
	EyebrowClass         = "text-[11px] font-semibold uppercase tracking-[0.16em] text-[var(--ctp-blue-ink)]"
	FieldLabelClass      = "grid gap-[.4rem] text-xs font-medium text-[var(--ctp-body)]"
	CodeChipClass        = "inline-flex items-center rounded-md border border-[var(--ctp-surface0)]/80 bg-[var(--ctp-crust)] px-[.6rem] py-[.28rem] font-mono text-xs leading-[1.35] text-[var(--ctp-subtext1)] [overflow-wrap:anywhere]"
	BrandMarkClass       = "inline-flex items-center justify-center border border-[var(--ctp-blue)]/30 bg-[image:var(--ctp-brand-bg)] text-[var(--ctp-blue-ink)] shadow-[inset_0_1px_0_var(--ctp-brand-highlight)]"
	EmptyStateClass      = "rounded-xl border border-dashed border-[var(--ctp-border-control)] p-6 text-center text-sm text-[var(--ctp-body)]"
	EmptyStateSmallClass = "rounded-lg border border-dashed border-[var(--ctp-border-control)]/70 px-3 py-2.5 text-xs text-[var(--ctp-muted)]"
	InputClass           = "min-w-0 w-full rounded-[10px] border border-[var(--ctp-border-control)] bg-[var(--ctp-crust)] px-[var(--control-px)] py-[var(--control-py)] text-base sm:text-[13px] leading-[1.35] text-[var(--ctp-text)] transition-[border-color,box-shadow,background-color] duration-150 placeholder:text-[var(--ctp-placeholder)] hover:border-[var(--ctp-border-control-hover)] focus-visible:border-[var(--ctp-blue)] focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[var(--ctp-blue)]/20"
	SpinnerClass         = "htmx-indicator hidden h-3 w-3 animate-spin rounded-full border-2 border-[var(--ctp-surface1)] border-t-[var(--ctp-blue)] [&.htmx-request]:inline-flex [.htmx-request_&]:inline-flex motion-reduce:animate-none"
	BodyClass            = "min-h-[100dvh] bg-[var(--ctp-crust)] bg-[image:var(--ctp-glow-blue)] font-sans text-[var(--ctp-text)] antialiased selection:bg-[var(--ctp-selection-bg)] selection:text-[var(--ctp-text)]"
)

func hasColorToken(extra, prefix string) bool {
	for _, tok := range strings.Fields(extra) {
		if strings.HasPrefix(tok, prefix+"[var(--") || tok == prefix+"transparent" || tok == prefix+"current" {
			return true
		}
	}
	return false
}

// Tone picks between two class/tone tokens based on a condition.
func Tone(ok bool, on, off string) string {
	if ok {
		return on
	}
	return off
}

// FieldInputClass appends layout/font utilities to the shared form input style.
func FieldInputClass(extra string) string {
	base := InputClass
	if hasColorToken(extra, "bg-") {
		base = strings.Replace(base, " bg-[var(--ctp-crust)]", "", 1)
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// EmptyStateClasses appends utilities to EmptyStateClass without emitting
// conflicting border color classes.
func EmptyStateClasses(extra string) string {
	base := EmptyStateClass
	if hasColorToken(extra, "border-") {
		base = strings.Replace(base, " border-[var(--ctp-border-control)]", "", 1)
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// PanelClass returns the shared panel surface; interactive adds a quiet hover state.
func PanelClass(interactive bool, extra string) string {
	base := "min-w-0 rounded-2xl border border-[var(--ctp-surface0)]/75 bg-[var(--ctp-base)]/65"
	if interactive {
		base += " transition-[border-color,background-color] duration-150 hover:border-[var(--ctp-surface1)] hover:bg-[var(--ctp-base)]/85"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// ButtonClass returns shared button styling for a variant.
func ButtonClass(variant, extra string) string {
	base := "inline-flex min-h-[44px] cursor-pointer items-center justify-center gap-[.45rem] rounded-[10px] border px-[var(--control-px)] py-[var(--control-py)] text-xs leading-[1.1] font-semibold whitespace-nowrap transition-[background-color,border-color,color,transform,box-shadow] duration-150 active:scale-[.985] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--ctp-blue)]/55 disabled:cursor-not-allowed lg:min-h-0 motion-reduce:transition-none"
	switch variant {
	case "primary":
		base += " border-[var(--ctp-accent-from)] bg-gradient-to-b from-[var(--ctp-accent-from)] to-[var(--ctp-accent-to)] text-[var(--ctp-on-accent)] shadow-[0_2px_10px_-6px_color-mix(in_srgb,var(--ctp-blue)_45%,transparent)] hover:border-[var(--ctp-accent-hover-from)] hover:from-[var(--ctp-accent-hover-from)] hover:to-[var(--ctp-accent-hover-to)] hover:text-[var(--ctp-on-accent)]"
	case "danger":
		base += " border-[var(--ctp-red)]/40 bg-[var(--ctp-red)]/10 text-[var(--ctp-red-ink)] hover:border-[var(--ctp-red)]/60 hover:bg-[var(--ctp-red)]/15 hover:text-[var(--ctp-red-ink)]"
	case "danger-soft":
		base += " border-[var(--ctp-red)]/25 bg-[var(--ctp-red)]/5 text-[var(--ctp-red-ink)] hover:border-[var(--ctp-red)]/50 hover:bg-[var(--ctp-red)]/10 hover:text-[var(--ctp-red-ink)]"
	case "danger-ghost":
		base += " border-transparent bg-transparent text-[var(--ctp-red-ink)] hover:border-transparent hover:bg-[var(--ctp-red)]/10 hover:text-[var(--ctp-red-ink)]"
	case "ghost":
		base += " border-transparent bg-transparent text-[var(--ctp-body)] hover:border-transparent hover:bg-[var(--ctp-surface0)]/70 hover:text-[var(--ctp-text)]"
	default:
		base += " border-[var(--ctp-border-control)] bg-[var(--ctp-mantle)] text-[var(--ctp-subtext1)] hover:border-[var(--ctp-border-control-hover)] hover:bg-[var(--ctp-surface0)] hover:text-[var(--ctp-text)]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// PillClass returns the shared pill/badge surface without conflicting with
// color overrides supplied in extra.
func PillClass(extra string) string {
	base := "inline-flex items-center gap-[.4rem] rounded-full border px-[.65rem] py-[.28rem] font-mono text-[11px] leading-[1.2]"
	if !hasColorToken(extra, "border-") {
		base += " border-[var(--ctp-surface0)]"
	}
	if !hasColorToken(extra, "bg-") {
		base += " bg-[var(--ctp-mantle)]/85"
	}
	if !hasColorToken(extra, "text-") {
		base += " text-[var(--ctp-subtext1)]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// DotClass returns the shared status dot for a tone (ok, warn, error, info, else muted).
func DotClass(tone, extra string) string {
	base := "h-2 w-2 flex-none rounded-full"
	switch tone {
	case "ok":
		base += " bg-[var(--ctp-green-ink)] shadow-[0_0_6px_color-mix(in_srgb,var(--ctp-green-ink)_35%,transparent)]"
	case "warn":
		base += " bg-[var(--ctp-yellow-ink)] shadow-[0_0_6px_color-mix(in_srgb,var(--ctp-yellow-ink)_30%,transparent)]"
	case "error":
		base += " bg-[var(--ctp-red-ink)] shadow-[0_0_6px_color-mix(in_srgb,var(--ctp-red-ink)_30%,transparent)]"
	case "info":
		base += " bg-[var(--ctp-blue-ink)] shadow-[0_0_6px_color-mix(in_srgb,var(--ctp-blue-ink)_30%,transparent)]"
	default:
		base += " bg-[var(--ctp-muted)]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// NavLinkClass returns the sidebar/mobile navigation link style.
func NavLinkClass(active bool) string {
	base := "flex items-center gap-[.7rem] rounded-xl px-3 py-2.5 text-[13px] font-medium transition-colors duration-150"
	if active {
		return base + " bg-[var(--ctp-blue)]/15 text-[var(--ctp-text)] shadow-[inset_3px_0_0_var(--ctp-blue)]"
	}
	return base + " text-[var(--ctp-body)] hover:bg-[var(--ctp-surface0)]/55 hover:text-[var(--ctp-text)]"
}

// NavIconClass returns the nav icon color/opacity for active state.
func NavIconClass(active bool) string {
	if active {
		return "h-[15px] w-[15px] flex-none text-[var(--ctp-blue-ink)] opacity-100"
	}
	return "h-[15px] w-[15px] flex-none opacity-75"
}

// NavCountClass returns the nav badge count style with a single color utility.
func NavCountClass(active bool, accent ...bool) string {
	if len(accent) > 0 && accent[0] {
		return "ml-auto font-mono text-[11px] text-[var(--ctp-green-ink)]"
	}
	if active {
		return "ml-auto font-mono text-[11px] text-[var(--ctp-lavender-ink)]"
	}
	return "ml-auto font-mono text-[11px] text-[var(--ctp-muted)]"
}

// IconTileClass returns a soft tinted icon tile background/foreground pair.
func IconTileClass(tone string) string {
	switch tone {
	case "green":
		return "bg-[var(--ctp-green)]/10 text-[var(--ctp-green-ink)]"
	case "yellow":
		return "bg-[var(--ctp-yellow)]/10 text-[var(--ctp-yellow-ink)]"
	case "red":
		return "bg-[var(--ctp-red)]/10 text-[var(--ctp-red-ink)]"
	case "purple":
		return "bg-[var(--ctp-lavender)]/10 text-[var(--ctp-lavender-ink)]"
	case "neutral":
		return "bg-[var(--ctp-surface0)]/60 text-[var(--ctp-subtext1)]"
	default:
		return "bg-[var(--ctp-blue)]/10 text-[var(--ctp-blue-ink)]"
	}
}

// PageBodyClass is used by the full-page login layout as well.
func PageBodyClass() string {
	return BodyClass
}
