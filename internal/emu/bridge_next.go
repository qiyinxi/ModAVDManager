package emu

import (
	"slices"
	"strings"

	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/instsettings"
)

const (
	nextBridgeBootPrefix = "androidboot.modavd.bridge."
	// A manager budget, not the mutable Android property limit. Leave room
	// for the other bootconfig entries and for the Windows command line.
	nextBridgeListBytes = 1024
)

type nextBridgeLists [3]string

var nextListNames = [...]string{"games", "nosigsegv", "chain"}

// Both the cold boot and a live replacement carry all three lists, never deltas. The launcher
// quotes each value in bootconfig without escaping it. Only validated package
// names, commas and the explicit empty sentinel (as in the environment) can
// cross this boundary. In particular a missing setting must not import the
// classic translator's recommended games or optimizations into the new one.
func encodeNextBridgeLists(s *instsettings.Settings) (nextBridgeLists, error) {
	var lists nextBridgeLists
	for i, list := range []struct {
		key      string
		packages []string
	}{
		{instsettings.KeyBridgeGames, s.BridgeGames},
		{instsettings.KeyNDKFastSigsegv, s.NDKFastSigsegv},
		{instsettings.KeyNDKDirectChain, s.NDKDirectChain},
	} {
		value := "0"
		if s.Source(list.key) != instsettings.Auto && len(list.packages) != 0 {
			size := len(list.packages) - 1 // commas
			for _, name := range list.packages {
				if !instsettings.ValidPackage(name) {
					return nextBridgeLists{}, errs.Newf(errs.InvalidArgument, "执行桥开机名单 %s 里有无效的包名", list.key)
				}
				size += len(name)
				if size > nextBridgeListBytes {
					return nextBridgeLists{}, errs.Newf(errs.InvalidArgument, "执行桥开机名单 %s 超过 %d 字节，请缩短名单", list.key, nextBridgeListBytes)
				}
			}
			value = strings.Join(list.packages, ",")
		}
		lists[i] = value
	}
	return lists, nil
}

func nextBridgeBootArgs(s *instsettings.Settings) ([]string, error) {
	lists, err := encodeNextBridgeLists(s)
	if err != nil {
		return nil, err
	}
	var args []string
	for i, value := range lists {
		args = append(args, "-append-userspace-opt", nextBridgeBootPrefix+nextListNames[i]+"="+value)
	}
	return args, nil
}

// addNextBridgeBootArgs uses Start's decision (capability, instance setting
// and NoBridge) and this boot's resolved settings. Do this after the manager
// has logged its plan, so its log never includes the user's package lists.
// Only the Play KernelSU ramdisk can consume them. Launcher options belong
// before any -qemu passthrough, not among the device arguments.
func (p *launchPlan) addNextBridgeBootArgs(inst *avd.Instance, wanted bool, s *instsettings.Settings) error {
	if !wanted || !inst.NextPlay() || s.NextKernelSU == "off" {
		return nil
	}
	at := slices.Index(p.args, "-qemu")
	if at < 0 {
		at = len(p.args)
	}
	if !slices.Contains(p.args[:at], "-ramdisk") {
		return nil
	}
	args, err := nextBridgeBootArgs(s)
	if err != nil {
		return err
	}
	p.args = slices.Insert(p.args, at, args...)
	return nil
}
