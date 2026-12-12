package emu

import (
	"os"
	"strings"

	"modavd/internal/avd"
	"modavd/internal/instsettings"
)

// bootSettings is the instance's modavd.toml for this start (instsettings, ModAVD/ModAVD#491), read once per start:
// an instance without one gets the template first (one that is there is never replaced). Nothing here stops a start:
// what of the file is not used is a warning each, and the switches pinned (not auto) are one line in the log (and so
// in the problem report).
func (m *Manager) bootSettings(inst *avd.Instance) instsettings.Settings {
	i := inst.Index
	if created, err := instsettings.EnsureTemplate(inst.Dir); err != nil {
		m.Log.Warnf("实例 %d 没能写设置文件模板 %s，这次按 auto 和环境变量开机: %v", i, instsettings.Path(inst.Dir), err)
	} else if created {
		m.Log.Infof("实例 %d 补上了设置文件模板 %s（里面的开关都是 auto）", i, instsettings.Path(inst.Dir))
	}
	s, warnings := instsettings.Load(inst.Dir, os.Getenv)
	for _, w := range warnings {
		m.Log.Warnf("实例 %d 的设置: %s", i, w)
	}
	if pinned := s.Fixed(); len(pinned) > 0 {
		m.Log.Infof("实例 %d 这次开机固定了的设置（其余都是 auto）: %s", i, strings.Join(pinned, "；"))
	}
	return s
}
