package theme

import "time"

// Palette is the emulator title bar's colours in one theme, 0xRRGGBB. The boot cover paints the title bar in them while the
// emulator's own is not there to show (ModAVD/ModAVD#327, #330), so the bar does not change colour when the cover goes.
//
// Keep these three in step, they are the same colours: the manager's top bar in internal/ui/web/app.css, the emulator's
// lean title bar (external/qemu lean-title-bar-logic.cpp palette(), the patch of ModAVD/ModAVD#386), and this file.
//   - Background: --bg (the top bar's --top-bg is --bg at 0.86 over --bg, so the same colour)
//   - Text: --text (the instance name)
//   - Hover, Pressed: --hover, --press laid over --bg (the title bar's buttons)
//   - Divider: --line-2
type Palette struct {
	Background, Text, Hover, Pressed, Divider uint32
}

var (
	LightPalette = Palette{Background: 0xF6F1EB, Text: 0x34221D, Hover: 0xEDE6E0, Pressed: 0xE7DFD9, Divider: 0xDCCDBF}
	DarkPalette  = Palette{Background: 0x16110F, Text: 0xF7EADB, Hover: 0x241E1B, Pressed: 0x2D2724, Divider: 0x43362E}
)

// PaletteFor is the palette of dark or light.
func PaletteFor(dark bool) Palette {
	if dark {
		return DarkPalette
	}
	return LightPalette
}

// PaletteOf is the palette choice p shows now (IsDark).
func PaletteOf(p string) Palette { return PaletteFor(IsDark(p)) }

// Follow is PaletteOf(p) for something that paints many times a second (the boot cover): System asks Windows again at
// most once every `every`, so a change of the app mode shows within that, as it does on the emulator's own title bar.
// Light and Dark never change. Not safe for concurrent use (the cover paints on one thread).
func Follow(p string, every time.Duration, now func() time.Time) func() Palette {
	if p != Light && p != Dark {
		p = System
	}
	var (
		pal  Palette
		read time.Time
		once bool
	)
	return func() Palette {
		if p != System {
			return PaletteOf(p)
		}
		if t := now(); !once || t.Sub(read) >= every || t.Before(read) {
			pal, read, once = PaletteOf(p), t, true
		}
		return pal
	}
}
