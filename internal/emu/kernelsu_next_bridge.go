package emu

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"modavd/internal/guestpatch"
	"modavd/internal/kernelsu"
)

const (
	nextBridgeModuleVersion = 9
	nextShimName            = "libmodavd_bridge.so"
	nextGateName            = "libmodavd_gate_next.so"
	nextShimPath            = "bridge/" + nextShimName
	nextGatePath            = "bridge/" + nextGateName
	nextBridgeMarker        = "MODAVD_BRIDGE_FILES"
)

// ModAVD/ModAVD 8ba07808, bridge/ built with -Next, NDK r27c x86_64.
// This pair is independent of the Classic payload and KernelSU itself.
// Staging both files is NOT permission to change the boot-time entry.
func nextBridgeProfile() kernelsu.Profile {
	return kernelsu.Profile{Files: []kernelsu.File{
		{Name: nextShimName, Size: 15208, SHA256: "599da863069235a79e02df211984a72cd351e742df7abc99efb1c9796f00ed67"},
		{Name: nextGateName, Size: 28016, SHA256: "2536e36ec972981547767aef2726c3e7b221189ed885a7be7c5959db32402ebe"},
	}}
}

type nextBridgePair struct {
	shim, gate       []byte
	shimSHA, gateSHA string
}

// No bridge-next directory is the normal case. If the optional bundle is
// incomplete or stale, keep the rest of the module and withdraw both files.
func readNextBridge(dir string, profile kernelsu.Profile) (*nextBridgePair, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		len(profile.Files) != 2 || profile.Files[0].Name != nextShimName || profile.Files[1].Name != nextGateName {
		return nil, fmt.Errorf("invalid Next bridge directory or profile")
	}
	for _, f := range profile.Files {
		st, err := os.Lstat(filepath.Join(dir, f.Name))
		if err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("missing or non-regular file: %s", f.Name)
		}
	}
	shim, err := profile.ReadVerified(dir, nextShimName)
	if err != nil {
		return nil, err
	}
	gate, err := profile.ReadVerified(dir, nextGateName)
	if err != nil {
		return nil, err
	}
	return &nextBridgePair{shim, gate, profile.Files[0].SHA256, profile.Files[1].SHA256}, nil
}

func (b *nextBridgePair) valid() bool {
	return len(b.shim) != 0 && len(b.gate) != 0 &&
		guestpatch.SHA256Hex(b.shim) == b.shimSHA && guestpatch.SHA256Hex(b.gate) == b.gateSHA
}

func (s nextModuleFiles) matchesBridge(r linkerAliasRecord, libs []nextLibrary, b *nextBridgePair) bool {
	if s.version != strconv.Itoa(nextBridgeModuleVersion) || !s.verifiedLinker(r) ||
		len(s.bridgeFiles) != 5 || s.bridgeFiles[nextShimPath] != b.shimSHA || s.bridgeFiles[nextGatePath] != b.gateSHA {
		return false
	}
	prop, post, boot := nextModuleScripts(r, libs, b)
	return s.bridgeFiles["module.prop"] == guestpatch.SHA256Hex([]byte(prop)) &&
		s.bridgeFiles["post-fs-data.sh"] == guestpatch.SHA256Hex([]byte(post)) &&
		s.bridgeFiles["boot-completed.sh"] == guestpatch.SHA256Hex([]byte(boot))
}

// This directory becomes a read-only lower layer. Reject links and extra
// entries (including dot files) rather than publishing anything else.
// Also used in nextProbe, inside a single-quoted guest shell command.
const nextBridgeDirCheck = `
bridge_pair_dir() (
  [ -d "$1" ] && [ ! -L "$1" ] || exit 1
  for f in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    [ ! -L "$f" ] || exit 1
    [ -e "$f" ] || continue
    case "$f" in
      "$1/libmodavd_bridge.so"|"$1/libmodavd_gate_next.so") ;;
      *) exit 1 ;;
    esac
  done
  [ -f "$1/libmodavd_bridge.so" ] && [ -f "$1/libmodavd_gate_next.so" ]
)
`

// Probe the actual live and staged bytes separately. Even an empty or
// invalid directory must not be mistaken for an uninstalled bridge.
const nextBridgeProbe = nextBridgeDirCheck + `
  if [ -e bridge ] || [ -L bridge ]; then
    echo ` + nextBridgeMarker + `
    if bridge_pair_dir bridge; then
      sha256sum module.prop post-fs-data.sh boot-completed.sh ` + nextShimPath + ` ` + nextGatePath + ` 2>/dev/null || true
    fi
  fi`

//go:embed kernelsu_next_bridge.sh
var nextBridgePostFS string

func (b *nextBridgePair) postFS() string {
	return nextBridgeDirCheck + strings.NewReplacer("@SHIM_SHA@", b.shimSHA, "@GATE_SHA@", b.gateSHA).Replace(nextBridgePostFS)
}

// A boot that never reached boot-completed must not retry automatically.
// The next cold boot uses the stock entry; replacing the module clears
// the guard. This only records boot completion, not application health.
const nextBridgeBootCompleted = `
MODDIR=${0%/*}
if [ "$(getprop sys.boot_completed)" = 1 ] &&
    [ "$(getprop ro.dalvik.vm.native.bridge)" = libmodavd_bridge.so ] &&
    [ -d "$MODDIR/.bridge-starting" ]; then
  rmdir "$MODDIR/.bridge-starting" || echo "<4>modavd: bridge trial not cleared" > /dev/kmsg
fi
`
