// Copyright 2026 jinghero. All rights reserved.

package emu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"modavd/internal/errs"
	"modavd/internal/guest"
	"modavd/internal/jsonord"
	"modavd/internal/regional"
	"modavd/internal/root"
)

// RegionalConfig contains choices and the last language request, never live guest observations.
type RegionalConfig struct {
	Language        string `json:"language"`
	TimeZone        string `json:"time_zone"`
	PendingLanguage string `json:"pending_language,omitempty"`
	LastLanguage    string `json:"last_language,omitempty"`
	// PendingTimeZone: the time zone is set at the next cold launch (a new instance, or set --timezone since).
	PendingTimeZone bool   `json:"pending_time_zone,omitempty"`
	Error           string `json:"error,omitempty"`
}

type RegionalGuest struct {
	Language string `json:"language"`
	TimeZone string `json:"time_zone"`
}

type RegionalResult struct {
	Index        int            `json:"index"`
	Supported    bool           `json:"supported"`
	Config       RegionalConfig `json:"config"`
	HostLanguage string         `json:"host_language,omitempty"`
	HostTimeZone string         `json:"host_time_zone,omitempty"`
	HostErrors   []string       `json:"host_errors,omitempty"`
	Guest        *RegionalGuest `json:"guest"` // null when offline or unreachable
	GuestError   string         `json:"guest_error,omitempty"`
}

func regionalConfig(meta *jsonord.Obj) *RegionalConfig {
	if !root.CurrentPlatform().Windows() {
		return nil
	}
	cfg := &RegionalConfig{Language: regional.Preserve, TimeZone: regional.Preserve}
	s, err := regional.Read(meta)
	if err != nil {
		cfg.Error = err.Error()
		return cfg
	}
	if s != nil {
		cfg.Language, cfg.TimeZone, cfg.LastLanguage = s.Language, s.TimeZone, s.LanguageApplied
		if s.LocaleRequest != nil {
			cfg.PendingLanguage = s.LocaleRequest.Locale
		}
		cfg.PendingTimeZone = s.TimeZoneRequest != ""
	}
	return cfg
}

func (m *Manager) readRegional(i int) (*regional.Settings, error) {
	meta, err := m.Root.ReadMetadata()
	if err != nil {
		return nil, err
	}
	s, err := regional.Read(meta.Obj().Get("instances").Obj().Get(strconv.Itoa(i)).Obj())
	if err != nil {
		return nil, errs.Wrap(errs.MetadataUnreadable, err, fmt.Sprintf("实例 %d 的语言/时区设置无效: %v", i, err))
	}
	return s, nil
}

// regionalChoices parses external choices before any instance files are changed.
func (m *Manager) regionalChoices(language, zone *string) (l, z *string, request *regional.LocaleRequest, err error) {
	if language == nil && zone == nil {
		return
	}
	if err = requireWindows(); err != nil {
		return nil, nil, nil, errs.New(errs.Unsupported, "实例语言/时区设置只支持 Windows")
	}
	if zone != nil {
		var value string
		value, err = regional.TimeZone(*zone)
		if err != nil {
			return
		}
		z = &value
	}
	if language != nil {
		var value string
		value, err = regional.Language(*language)
		if err != nil {
			return
		}
		l = &value
		if value != regional.Preserve {
			target := value
			if target == regional.Host {
				target, err = m.hostLanguage()
				if err != nil {
					err = errs.Wrap(errs.NotReady, err, "读不出 Windows 界面语言: "+err.Error())
					return
				}
				target, err = regional.Language(target)
				if err != nil || target == regional.Host || target == regional.Preserve {
					err = errs.New(errs.NotReady, "Windows 返回的界面语言无效")
					return
				}
			}
			request, err = regional.NewLocaleRequest(target)
		}
	}
	return
}

func (m *Manager) newRegional(language, zone *string) (*regional.Settings, error) {
	if !root.CurrentPlatform().Windows() && language == nil && zone == nil {
		return nil, nil
	}
	host := regional.Host
	if language == nil {
		language = &host
	}
	if zone == nil {
		zone = &host
	}
	l, z, request, err := m.regionalChoices(language, zone)
	if err != nil {
		return nil, err
	}
	zoneRequest, err := regional.NewRequestID()
	if err != nil {
		return nil, err
	}
	return &regional.Settings{Language: *l, TimeZone: *z, LocaleRequest: request, TimeZoneRequest: zoneRequest}, nil
}

// saveRegional saves an explicit choice (set): a language makes its own request (request), a time zone a new
// time-zone request, so either is set once at the next cold launch.
func (m *Manager) saveRegional(i int, language, zone *string, request *regional.LocaleRequest) error {
	var zoneRequest string
	if zone != nil {
		var err error
		if zoneRequest, err = regional.NewRequestID(); err != nil {
			return err
		}
	}
	l, err := m.Root.LockInstanceConfig(i)
	if err != nil {
		return err
	}
	defer l.Unlock()
	if _, err := m.instance(i); err != nil {
		return err
	}
	return m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
		s, err := regional.Read(meta)
		if err != nil {
			return err
		}
		if s == nil {
			s = &regional.Settings{Language: regional.Preserve, TimeZone: regional.Preserve}
		}
		if language != nil {
			s.Language, s.LocaleRequest = *language, request
		}
		if zone != nil {
			s.TimeZone, s.TimeZoneRequest = *zone, zoneRequest
		}
		s.Set(meta)
		return nil
	})
}

func (m *Manager) localeBootPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".locale")
}

// zoneBootPath is the receipt of the time-zone request a cold launch carried (regionalLaunch, applyZoneOnce).
func (m *Manager) zoneBootPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".timezone")
}

// KeepGuestTimeZoneEnv=1 tells the emulator not to set Android's time zone at boot (no qemu.timezone boot property),
// so Android keeps its own (ModAVD/ModAVD#372). Emulators without that patch ignore it and set the zone at every boot,
// to -timezone or, without it, to what they detect (on Windows they cannot name the host's zone: Android gets GMT).
const KeepGuestTimeZoneEnv = "MODAVD_KEEP_GUEST_TIMEZONE"

// regionalLaunch runs for every cold launch. The receipt freezes which language request belongs to that boot,
// so a settings edit while Android is running waits for the next cold launch, even if start adopts that process.
//
// Time zone (ModAVD/ModAVD#372): set once. -timezone follows the saved choice at every launch as before (host: the
// host's IANA zone now, a name as it is, preserve: none), so an emulator without the patch behaves as it did. Only the
// launch that carries a pending time-zone request (regional.Settings.TimeZoneRequest: a new instance, or set
// --timezone since) leaves KeepGuestTimeZoneEnv out, so that the emulator sets the zone; it writes the request's receipt,
// and applyZoneOnce clears the request after that boot. Every other launch, also of an instance made before (no
// request, or no regional section at all), gets KeepGuestTimeZoneEnv=1 and Android keeps its zone.
func (m *Manager) regionalLaunch(i int) (args, env []string, err error) {
	if !root.CurrentPlatform().Windows() {
		return nil, nil, nil
	}
	s, err := m.readRegional(i)
	if err != nil {
		return nil, nil, err
	}
	if s != nil && s.LocaleRequest != nil {
		if err := writeFileReplace(m.localeBootPath(i), []byte(s.LocaleRequest.ID), strconv.Itoa(os.Getpid())); err != nil {
			return nil, nil, err
		}
	} else {
		os.Remove(m.localeBootPath(i)) // stale receipts have no effect without a pending request
	}
	if s != nil && s.TimeZoneRequest != "" {
		if err := writeFileReplace(m.zoneBootPath(i), []byte(s.TimeZoneRequest), strconv.Itoa(os.Getpid())); err != nil {
			return nil, nil, err
		}
	} else {
		os.Remove(m.zoneBootPath(i))
		env = []string{KeepGuestTimeZoneEnv + "=1"}
	}
	if s == nil || s.TimeZone == regional.Preserve {
		return nil, env, nil
	}
	zone := s.TimeZone
	if zone == regional.Host {
		zone, err = m.hostTimeZone()
		if err == nil {
			zone, err = regional.TimeZone(zone)
		}
		if err == nil && (zone == regional.Host || zone == regional.Preserve) {
			err = fmt.Errorf("宿主返回了无效时区 %q", zone)
		}
		if err != nil {
			m.Log.Warnf("实例 %d 读不出宿主 IANA 时区，这次不给模拟器传时区: %v", i, err)
			return nil, env, nil
		}
	}
	return []string{"-timezone", zone}, env, nil
}

// applyZoneOnce clears the time-zone request this boot carried (its receipt from regionalLaunch): the emulator set the
// zone at this boot, and from the next launch on Android keeps its own. A request saved after this launch (another
// set --timezone) has another id and stays for the next cold launch; an adopted boot changes nothing.
func (m *Manager) applyZoneOnce(i int, mode bootSetup) error {
	if !root.CurrentPlatform().Windows() || mode == setupAdopted {
		return nil
	}
	bootID, err := os.ReadFile(m.zoneBootPath(i))
	if errors.Is(err, os.ErrNotExist) {
		return nil // this boot carried no request
	} else if err != nil {
		return err
	}
	return m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
		current, err := regional.Read(meta)
		if err != nil || current == nil || current.TimeZoneRequest == "" || current.TimeZoneRequest != string(bootID) {
			return err
		}
		current.TimeZoneRequest = ""
		current.Set(meta)
		return nil
	})
}

func (m *Manager) regionalCommand(ctx context.Context, i int, request *regional.LocaleRequest) (map[string]string, error) {
	local, err := guest.LocalRegional(filepath.Join(os.TempDir(), "modavd-guest"))
	if err != nil {
		return nil, err
	}
	const remote = "/data/local/tmp/modavd-regional.dex"
	if !m.push(ctx, i, local, remote) {
		return nil, fmt.Errorf("推送语言助手失败")
	}
	command := "env CLASSPATH=" + remote + " app_process / org.modavd.regional.Regional"
	if request != nil {
		command += " " + request.ID + " " + request.Locale
	}
	result := m.su(ctx, i, command, 0)
	if result.Code != 0 {
		return nil, fmt.Errorf("客体语言接口失败: %s", tail(result.Out, 400))
	}
	values := map[string]string{}
	for _, line := range outputLines(result.Out) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[key] = value
		}
	}
	if values["language"] == "" || values["time_zone"] == "" {
		return nil, fmt.Errorf("客体语言/时区读回不完整")
	}
	return values, nil
}

func (m *Manager) applyRegional(ctx context.Context, i int, mode bootSetup) error {
	if !root.CurrentPlatform().Windows() || mode == setupAdopted {
		return nil
	}
	s, err := m.readRegional(i)
	if err != nil || s == nil || s.LocaleRequest == nil {
		return err
	}
	request := s.LocaleRequest
	bootID, err := os.ReadFile(m.localeBootPath(i))
	if err != nil {
		return err
	}
	if string(bootID) != request.ID {
		return nil
	} // a later explicit edit is for the next cold launch
	values, err := m.regionalCommand(ctx, i, request)
	if err != nil {
		return err
	}
	if values["applied"] != request.ID {
		return fmt.Errorf("客体没有确认语言请求")
	}
	return m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
		current, err := regional.Read(meta)
		if err != nil {
			return err
		}
		if current != nil && current.LocaleRequest != nil && current.LocaleRequest.ID == request.ID {
			current.LocaleRequest = nil
			current.LanguageApplied = request.Locale
			current.Set(meta)
		}
		return nil
	})
}

// Regional reads live values only on demand, not on the manager's instance poll.
func (m *Manager) Regional(ctx context.Context, i int) (*RegionalResult, error) {
	in, err := m.Info(ctx, i)
	if err != nil {
		return nil, err
	}
	result := &RegionalResult{Index: i, Supported: root.CurrentPlatform().Windows()}
	if !result.Supported {
		return result, nil
	}
	result.Config = *in.Regional
	if result.HostLanguage, err = m.hostLanguage(); err != nil {
		result.HostErrors = append(result.HostErrors, err.Error())
	}
	if result.HostTimeZone, err = m.hostTimeZone(); err != nil {
		result.HostErrors = append(result.HostErrors, err.Error())
	}
	if in.Booted && in.Busy == "" {
		// Unchanged Android 14 guests may only have ro.product.locale. Reading properties needs no helper or root.
		// Each value is labeled: adb output loses blank lines at its ends, so an empty property has no position.
		res := m.shell(ctx, i, `echo "language=$(getprop persist.sys.locale "$(getprop ro.product.locale)")"; `+
			`echo "time_zone=$(getprop persist.sys.timezone)"`, statusAdbTimeout)
		if res.Code != 0 {
			result.GuestError = "客体语言/时区读取失败: " + tail(res.Out, 400)
		} else {
			result.Guest, result.GuestError = parseGuestRegional(res.Out)
		}
	}
	return result, nil
}

// parseGuestRegional reads the labeled property output. A missing language fails the read; an empty time zone (the
// property was never set) does not, it stays "" next to the language that was read.
func parseGuestRegional(out string) (*RegionalGuest, string) {
	values := map[string]string{}
	for _, line := range outputLines(out) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[key] = strings.TrimSpace(value)
		}
	}
	language, ok := values["language"]
	if _, hasZone := values["time_zone"]; !ok || !hasZone {
		return nil, "客体语言/时区读回不完整"
	}
	// A locale list ("zh-CN,en-US") is ordered by preference; the first one is the language in use.
	language, _, _ = strings.Cut(language, ",")
	if language = strings.TrimSpace(language); language == "" {
		return nil, "客体语言读回为空"
	}
	return &RegionalGuest{Language: language, TimeZone: values["time_zone"]}, ""
}
