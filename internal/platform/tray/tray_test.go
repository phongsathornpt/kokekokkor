package tray

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestEmbeddedTrayIconsValid(t *testing.T) {
	oneX, twoX := TemplatePNGs()
	for name, raw := range map[string][]byte{
		"template1x": oneX,
		"template2x": twoX,
		"ready":      IconPNG(StateReady),
		"error":      IconPNG(StateError),
	} {
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s invalid PNG: %v", name, err)
		}
		if img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
			t.Fatalf("%s empty bounds: %v", name, img.Bounds())
		}
	}

	for name, ico := range map[string][]byte{
		"ready.ico": IconICO(StateReady),
		"error.ico": IconICO(StateError),
	} {
		if len(ico) < 22 || binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
			t.Fatalf("%s invalid ICO header", name)
		}
		if count := binary.LittleEndian.Uint16(ico[4:6]); count != 3 {
			t.Fatalf("%s expected 3 icon sizes, got %d", name, count)
		}
	}
}
