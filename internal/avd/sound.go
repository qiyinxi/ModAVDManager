package avd

import (
	"bytes"
	"encoding/json"
	"strings"

	"modavd/internal/errs"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

// SoundMode is the instance's sound setting (SoundKey; ModAVD/ModAVD#373): when its boots get host sound and a guest
// sound card.
type SoundMode string

const (
	// SoundAlways: every boot, windowed or headless.
	SoundAlways SoundMode = "always"
	// SoundWindow: only a boot with the emulator window; a headless one (AUTO-MAS, scripts) saves the CPU.
	SoundWindow SoundMode = "window"
	// SoundOff: no boot (the default).
	SoundOff SoundMode = "off"
)

// SoundModes are the three modes in the order the settings offer them.
var SoundModes = []SoundMode{SoundAlways, SoundWindow, SoundOff}

// Valid: m is one of SoundModes.
func (m SoundMode) Valid() bool {
	return m == SoundAlways || m == SoundWindow || m == SoundOff
}

// On: some boots have sound, i.e. a windowed boot has it; what Update writes into config.ini (each boot then writes
// its own, ApplySound).
func (m SoundMode) On() bool { return m == SoundAlways || m == SoundWindow }

// Card: a boot that is headless or not gets a sound card.
func (m SoundMode) Card(headless bool) bool {
	return m == SoundAlways || (m == SoundWindow && !headless)
}

// ParseSoundMode reads a mode as the command line and the API take it, case-insensitively: always, window, off, and
// on for always (the old --sound on). ok=false for anything else.
func ParseSoundMode(s string) (SoundMode, bool) {
	switch m := SoundMode(strings.ToLower(strings.TrimSpace(s))); m {
	case SoundAlways, SoundWindow, SoundOff:
		return m, true
	case "on":
		return SoundAlways, true
	}
	return "", false
}

// SoundModeJSON reads the sound value of an API or MCP request: a mode string (ParseSoundMode), or the boolean of
// callers from before ModAVD/ModAVD#373 (true always, false off). Absent or null is nil.
func SoundModeJSON(raw []byte) (*SoundMode, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m SoundMode
	switch string(raw) {
	case "true":
		m = SoundAlways
	case "false":
		m = SoundOff
	default:
		var s string
		ok := false
		if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
			m, ok = ParseSoundMode(s)
		}
		if !ok {
			return nil, soundModeInvalid()
		}
	}
	return &m, nil
}

func soundModeInvalid() error {
	return errs.New(errs.InvalidArgument, "sound 只能是 always（一直开启）、window（只在带窗口时开启）或 off（不开启）；老的 true / false 也认")
}

// SoundModeMeta is the sound mode of the instance with metadata meta (SoundKey): one of the mode strings as it is,
// the boolean from before ModAVD/ModAVD#373 (true always, false off), and SoundOff for nil metadata, a missing key
// or any other value.
func SoundModeMeta(meta *jsonord.Obj) SoundMode {
	v := meta.Get(SoundKey)
	if on, ok := v.BoolVal(); ok {
		if on {
			return SoundAlways
		}
		return SoundOff
	}
	if s, ok := v.Str(); ok {
		if m := SoundMode(s); m.Valid() {
			return m
		}
	}
	return SoundOff
}

// SoundConfig is config.ini's sound keys for a boot with or without a sound card: hw.audioInput and hw.audioOutput,
// both yes or both no. The emulator's real switch is its arguments (-audio none, -feature -VirtioSndCard); these
// keys only say the same in config.ini.
func SoundConfig(on bool) [][2]string {
	v := "no"
	if on {
		v = "yes"
	}
	return [][2]string{{"hw.audioInput", v}, {"hw.audioOutput", v}}
}

// ApplySound writes SoundConfig(on) into config.ini when either key differs and returns whether it wrote: the boot
// about to start has a sound card or not (SoundMode.Card). Only while stopped, before the boot. Under the instance's
// root.LockInstanceConfig, like Update.
func ApplySound(r *root.Root, i int, on bool) (bool, error) {
	l, noDir, err := lockInstance(r, i)
	if err != nil {
		return false, err
	}
	if noDir {
		return false, configUnreadable(i, notFound(i))
	}
	defer l.Unlock()
	path := ConfigPath(r, i)
	cfg, err := ReadIni(path)
	if err != nil || cfg.Len() == 0 {
		return false, configUnreadable(i, err)
	}
	changes := SoundConfig(on)
	same := true
	for _, kv := range changes {
		if v, ok := cfg.Get(kv[0]); !ok || v != kv[1] {
			same = false
			break
		}
	}
	if same {
		return false, nil
	}
	for _, kv := range changes {
		cfg.Set(kv[0], kv[1])
	}
	if err := WriteIni(path, cfg); err != nil {
		return false, err
	}
	return true, nil
}
