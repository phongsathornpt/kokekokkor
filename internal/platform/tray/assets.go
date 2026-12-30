package tray

import _ "embed"

// Canonical tray icon assets pre-rasterized from internal/platform/tray/assets/*.svg
// via `make tray-icons`.
var (
	//go:embed assets/tray-template.png
	iconTemplate1x []byte
	//go:embed assets/tray-template@2x.png
	iconTemplate2x []byte
	//go:embed assets/tray-ready.png
	iconReadyPNG []byte
	//go:embed assets/tray-error.png
	iconErrorPNG []byte
	//go:embed assets/tray-ready.ico
	iconReadyICO []byte
	//go:embed assets/tray-error.ico
	iconErrorICO []byte
)

// TemplatePNGs returns the monochrome 1x (22px) and 2x (44px) PNGs for macOS menu bar.
func TemplatePNGs() (oneX, twoX []byte) {
	return iconTemplate1x, iconTemplate2x
}

// IconPNG returns the 32x32 PNG for the given state (Linux StatusNotifierItem).
func IconPNG(state IconState) []byte {
	if state == StateError {
		return iconErrorPNG
	}
	return iconReadyPNG
}

// IconICO returns the multi-size ICO (16/32/48) for the given state (Windows NotifyIcon).
func IconICO(state IconState) []byte {
	if state == StateError {
		return iconErrorICO
	}
	return iconReadyICO
}
