package shared

// Shared utility-class helpers for the admin UI. Every class string emitted by
// these functions appears in rendered DOM, so the vendored Tailwind browser
// runtime compiles it without a build step.

const (
	EyebrowClass         = "text-[10px] font-semibold uppercase tracking-[0.16em] text-[#67c9f5]"
	FieldLabelClass      = "grid gap-[.35rem] text-[11px] font-medium text-[#9aa4b5]"
	CodeChipClass        = "inline-flex items-center rounded-lg border border-[#1d232d] bg-[#080a0e] px-[.55rem] py-[.24rem] font-mono text-[11px] leading-[1.35] text-[#b9c3d2] [overflow-wrap:anywhere]"
	BrandMarkClass       = "inline-flex items-center justify-center border border-sky-400/30 bg-[radial-gradient(circle_at_30%_20%,rgba(56,189,248,0.35),rgba(15,23,42,0.9))] text-sky-300 shadow-[inset_0_1px_0_rgba(255,255,255,0.08)]"
	EmptyStateClass      = "rounded-xl border border-dashed border-white/[.08] p-6 text-center text-sm text-neutral-400"
	EmptyStateSmallClass = "rounded-lg border border-dashed border-white/[.08] px-2.5 py-2 text-[11px] text-neutral-500"
	InputClass           = "min-w-0 w-full rounded-[10px] border border-[#222833] bg-[#080a0e] px-3 py-[.55rem] text-[13px] leading-[1.35] text-[#eef2f7] transition-[border-color,box-shadow,background-color] duration-150 placeholder:text-[#5d6678] hover:border-[#323b4a] focus:border-sky-400 focus:outline-none focus:ring-[3px] focus:ring-sky-400/15"
	SpinnerClass         = "htmx-indicator hidden h-3 w-3 animate-spin rounded-full border-2 border-[#2b3340] border-t-sky-400 [&.htmx-request]:inline-flex [.htmx-request_&]:inline-flex motion-reduce:animate-none"
	BodyClass            = "min-h-[100dvh] bg-[#06070a] bg-[radial-gradient(ellipse_65%_40%_at_18%_-8%,rgba(56,189,248,0.09),transparent_62%)] text-neutral-100 antialiased selection:bg-sky-500/30 selection:text-sky-100"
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
	base := "rounded-2xl border border-white/[.07] bg-gradient-to-b from-white/[.032] to-white/[.008] shadow-[inset_0_1px_0_rgba(255,255,255,0.03)]"
	if interactive {
		base += " transition-[border-color,transform,background-color] duration-200 hover:-translate-y-px hover:border-white/[.12]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// ButtonClass returns shared button styling for a variant.
func ButtonClass(variant, extra string) string {
	base := "inline-flex items-center justify-center gap-[.45rem] rounded-[10px] border px-[.85rem] py-[.55rem] text-xs leading-[1.1] font-semibold whitespace-nowrap transition-[background-color,border-color,color,transform,box-shadow] duration-150 active:scale-[.985] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400/55 motion-reduce:transition-none"
	switch variant {
	case "primary":
		base += " border-sky-400 bg-gradient-to-b from-[#52cafb] to-[#0ea5e9] text-[#03141d] shadow-[0_8px_20px_-10px_rgba(56,189,248,0.65)] hover:border-sky-300 hover:from-[#6ad4fc] hover:to-[#22b3f3] hover:text-[#03141d]"
	case "light":
		base += " border-[#eef2f7] bg-[#eef2f7] text-[#0a0c10] hover:border-white hover:bg-white hover:text-[#0a0c10]"
	case "danger":
		base += " border-red-900/75 bg-red-950/40 text-red-300 hover:border-red-800/85 hover:bg-red-900/50 hover:text-red-200"
	case "danger-soft":
		base += " border-red-900/40 bg-red-950/20 text-red-300 hover:border-red-800/70 hover:bg-red-900/40 hover:text-red-200"
	case "ghost":
		base += " border-transparent bg-transparent text-neutral-400 hover:border-transparent hover:bg-neutral-900 hover:text-neutral-200"
	default:
		base += " border-[#242b36] bg-[#0d1117] text-[#dde3ed] hover:border-[#3a4454] hover:bg-[#141a23]"
	}
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// PillClass returns the shared pill/badge surface.
func PillClass(extra string) string {
	base := "inline-flex items-center gap-[.4rem] rounded-full border border-[#1f2632] bg-[#0b0e13]/85 px-[.65rem] py-[.28rem] font-mono text-[11px] leading-[1.2] text-[#b6c0cf]"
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
		base += " bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.45)]"
	case "warn":
		base += " bg-amber-400 shadow-[0_0_8px_rgba(251,191,36,0.4)]"
	default:
		base += " bg-[#3f4451]"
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
		return base + " bg-gradient-to-r from-sky-400/[.14] to-sky-400/[.035] text-white shadow-[inset_0_0_0_1px_rgba(56,189,248,0.18)]"
	}
	return base + " text-[#8f99aa] hover:bg-white/[.035] hover:text-[#e9eef6]"
}

// NavIconClass returns the nav icon color/opacity for active state.
func NavIconClass(active bool) string {
	if active {
		return "h-[15px] w-[15px] flex-none text-sky-400 opacity-100"
	}
	return "h-[15px] w-[15px] flex-none opacity-75"
}

// NavCountClass returns the nav badge count style.
func NavCountClass(active bool) string {
	if active {
		return "ml-auto font-mono text-[11px] text-sky-200"
	}
	return "ml-auto font-mono text-[11px] text-[#858f9f]"
}

// PageBodyClass is used by the full-page login layout as well.
func PageBodyClass() string {
	return BodyClass
}
