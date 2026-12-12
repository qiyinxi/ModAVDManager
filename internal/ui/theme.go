package ui

import (
	"net/http"

	"modavd/internal/errs"
	"modavd/internal/theme"
)

// The manager's light / dark choice (ModAVD/ModAVD#386) is saved for the Windows user (internal/theme, theme.json), not
// in the page's own storage: every emulator the manager or the CLI starts gets it as MODAVD_THEME for its title bar.

type themeView struct {
	Preference string `json:"preference"` // "system", "light" or "dark"
	Saved      bool   `json:"saved"`      // false: nothing saved yet (the page moves its own old choice over once)
}

func currentTheme() themeView {
	p, ok := theme.Saved()
	return themeView{Preference: p, Saved: ok}
}

// handleTheme is GET /api/theme.
func (s *server) handleTheme(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentTheme())
}

// handleSetTheme is PUT /api/theme {"preference":"system"|"light"|"dark"}: saves the choice for this Windows user.
// Emulators started from now on get it; running ones keep theirs until they start again.
func (s *server) handleSetTheme(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Preference *string `json:"preference"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Preference == nil {
		writeError(w, errs.New(errs.Usage, "缺少 preference"))
		return
	}
	p := *req.Preference
	if !theme.Valid(p) {
		writeError(w, errs.Newf(errs.InvalidArgument, "不认识的主题 %q", p))
		return
	}
	if err := theme.SavePreference(p); err != nil {
		writeError(w, errs.Wrap(errs.Internal, err, "保存主题设置失败: "+err.Error()))
		return
	}
	s.log.Infof("界面主题改为 %s", p)
	writeJSON(w, http.StatusOK, currentTheme())
}
