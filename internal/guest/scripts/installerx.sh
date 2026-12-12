#!/system/bin/sh
# ModAVD: replace the stock PackageInstaller with InstallerX-Revived in the instance's writable system overlay
# (ModAVD/ModAVD#294), run as root by modavd (internal/emu/installerx.go):
#   sh installerx.sh install|status|postboot|check|recover|recover-stock <dir> [boot_id] [operation or expected hashes]
# <dir> holds want.txt ("<apk_sha256> <xml_sha256> <operation>") and, for install, InstallerXRevived.apk and
# privapp-permissions.xml. Each run ends with one line "RESULT <word>":
#   install:  installed | unchanged | not-writable | bad-file | unsafe | failed | busy
#   status:   installed | absent | outdated
#   postboot: ok | marked | absent | failed
#   check: installed | safe | unsafe | busy; recover, recover-stock: safe | unsafe | busy
# MODAVD_IX_ROOT prefixes every absolute path (tests only; unset in the guest).
R=${MODAVD_IX_ROOT:-}
ACT=$1
D=$2
BOOT_ID=$3
PKG=com.rosan.installer.x.revived
APK_DIR=/system/priv-app/InstallerXRevived
APK_DST=$APK_DIR/InstallerXRevived.apk
XML_DIR=/system/etc/permissions
XML_DST=$XML_DIR/privapp-permissions-com.rosan.installer.x.revived.xml
NOTIFIED_MARKER=/data/local/tmp/modavd-installerx.notified
OVERLAY_NAME=ModAVDInstallerX
OVERLAY_ID="com.android.shell:$OVERLAY_NAME"
OVERLAY_RES=com.android.settings:string/config_package_installer_package_name
# Keep the stock backup outside $D (/data/local/tmp/modavd-installerx) so a host-side timeout cleanup of $D cannot
# delete a backup while this script is still rolling back.
BACKUP_DIR="$R/data/local/tmp/modavd-installerx-backup"
PREVIOUS="$BACKUP_DIR/previous"
LOCK_FILE="$R/data/local/tmp/modavd-installerx.lock"

result() { echo "RESULT $1"; exit "${2:-0}"; }
sum() { sha256sum "$1" 2>/dev/null | cut -d' ' -f1; }

dir_has_apk() {
  for f in "$1"/*.apk; do
    [ -f "$f" ] && return 0
  done
  return 1
}

native_present() {
  dir_has_apk "$R/system/priv-app/GooglePackageInstaller" || dir_has_apk "$R/system/priv-app/PackageInstaller"
}

installer_dirs() {
  for d in "$R/system/priv-app/GooglePackageInstaller" "$R/system/priv-app/PackageInstaller" "$R$APK_DIR"; do
    dir_has_apk "$d" && echo "${d##*/}"
  done
}

unsafe() {
  echo "$1"
  dirs=$(installer_dirs | tr '\n' ' ')
  echo "system installer directories: ${dirs:-none}"
  result unsafe 1
}

good_layout() {
  layout=$(installer_dirs)
  case "$layout" in
    GooglePackageInstaller|PackageInstaller)
      dir="$R/system/priv-app/$layout"
      [ -s "$dir/$layout.apk" ] || [ -s "$dir/base.apk" ]
      ;;
    InstallerXRevived) [ -s "$R$APK_DST" ] && [ -s "$R$XML_DST" ] ;;
    *) return 1 ;;
  esac
}

lock_installer() {
  mkdir -p "$R/data/local/tmp" || result busy 1
  exec 9>>"$LOCK_FILE" || result busy 1
  # Android's mksh closes higher descriptors before an external command unless passed explicitly.
  flock -n 9 9>&9 || result busy 1
}

require_installer_boot() {
  [ -n "$BOOT_ID" ] && [ "$(cat "$R/proc/sys/kernel/random/boot_id")" = "$BOOT_ID" ] ||
    unsafe "the instance rebooted during installer deployment or recovery"
}

read_want() {
  [ -f "$D/want.txt" ] || { echo "no $D/want.txt"; result failed 1; }
  read -r WANT_APK WANT_XML WANT_OPERATION < "$D/want.txt"
  [ -n "$WANT_APK" ] && [ -n "$WANT_XML" ] || { echo "bad $D/want.txt"; result failed 1; }
}

check_state() {
  GOT_APK=$(sum "$R$APK_DST")
  GOT_XML=$(sum "$R$XML_DST")
  if [ "$GOT_APK" = "$WANT_APK" ] && [ "$GOT_XML" = "$WANT_XML" ] && ! native_present; then
    STATE=installed
  elif [ -z "$GOT_APK" ] && [ -z "$GOT_XML" ]; then
    STATE=absent
  else
    STATE=outdated
  fi
}

stage_copy() {
  src=$1
  dst=$2
  want=$3
  tmp="$dst.new"
  rm -f "$tmp" 2>/dev/null
  cp "$src" "$tmp" || return 1
  chown 0:0 "$tmp" || return 1
  chmod 644 "$tmp" || return 1
  chcon u:object_r:system_file:s0 "$tmp" || return 1
  got=$(sum "$tmp")
  [ "$got" = "$want" ] || { echo "copy hash mismatch for $dst: $got != $want"; rm -f "$tmp"; return 1; }
  return 0
}

# Save the one currently usable installer. Publish the journal only after the copy and its hashes are durable.
backup_installer() {
  name=$1
  src="$R/system/priv-app/$name"
  rm -rf "$BACKUP_DIR" || return 1
  mkdir -p "$BACKUP_DIR" || return 1
  cp -rp "$src" "$BACKUP_DIR/$name" || return 1
  sums="$BACKUP_DIR/$name.sums"
  : > "$sums" || return 1
  for apk in "$src"/*.apk; do
    [ -f "$apk" ] || continue
    base=${apk##*/}
    want_s=$(sum "$apk")
    [ -n "$want_s" ] && [ "$(sum "$BACKUP_DIR/$name/$base")" = "$want_s" ] || return 1
    echo "$want_s $base" >> "$sums" || return 1
  done
  if [ "$name" = InstallerXRevived ]; then
    cp "$R$XML_DST" "$BACKUP_DIR/permissions.xml" || return 1
    xml_s=$(sum "$R$XML_DST")
    [ -n "$xml_s" ] && [ "$(sum "$BACKUP_DIR/permissions.xml")" = "$xml_s" ] || return 1
    echo "$xml_s" > "$BACKUP_DIR/permissions.sha256" || return 1
  fi
  sync && echo "$name" > "$PREVIOUS.new" && mv "$PREVIOUS.new" "$PREVIOUS" && sync
}

# Restore only missing or hash-mismatched files from $src into $dst. Files (including .apk) are restored before
# subdirectories (like oat/), and recursive calls run in a subshell so POSIX sh globals (src/dst/item/base) are not
# clobbered.
restore_dir() {
  src=$1
  dst=$2
  if [ ! -d "$dst" ]; then
    mkdir -p "$dst" || return 1
    chown 0:0 "$dst" || return 1
    chmod 755 "$dst" || return 1
    chcon u:object_r:system_file:s0 "$dst" || return 1
  fi
  for item in "$src"/*; do
    [ -f "$item" ] || continue
    base=${item##*/}
    if [ -f "$dst/$base" ] && [ "$(sum "$dst/$base")" = "$(sum "$item")" ]; then
      continue
    fi
    cp "$item" "$dst/$base.restore" || return 1
    chown 0:0 "$dst/$base.restore" || return 1
    chmod 644 "$dst/$base.restore" || return 1
    chcon u:object_r:system_file:s0 "$dst/$base.restore" || return 1
    mv "$dst/$base.restore" "$dst/$base" || { rm -f "$dst/$base.restore" 2>/dev/null; return 1; }
  done
  for item in "$src"/*; do
    [ -d "$item" ] || continue
    base=${item##*/}
    ( restore_dir "$item" "$dst/$base" ) || return 1
  done
  return 0
}

verify_apks() {
  [ -s "$2" ] || return 1
  while read -r want_s base; do
    [ -n "$want_s" ] && [ -n "$base" ] && [ "$(sum "$1/$base")" = "$want_s" ] || return 1
  done < "$2"
  return 0
}

# Sync the safe layout before removing the journal. Leftover backup files after the journal is gone are harmless.
finish_transaction() {
  sync && rm -f "$PREVIOUS" && sync || return 1
  rm -rf "$BACKUP_DIR" 2>/dev/null || echo "installer backup cleanup deferred"
}

restore_installer() {
  name=$(cat "$PREVIOUS") || return 1
  case "$name" in
    GooglePackageInstaller|PackageInstaller|InstallerXRevived) ;;
    *) return 1 ;;
  esac
  dst="$R/system/priv-app/$name"
  sums="$BACKUP_DIR/$name.sums"
  verify_apks "$BACKUP_DIR/$name" "$sums" || return 1
  # Auxiliary files are best effort. Every APK must match the saved copy before we remove a replacement.
  ( restore_dir "$BACKUP_DIR/$name" "$dst" ) || true
  verify_apks "$dst" "$sums" || return 1
  if [ "$name" = InstallerXRevived ]; then
    xml_s=$(cat "$BACKUP_DIR/permissions.sha256") || return 1
    [ -n "$xml_s" ] || return 1
    if [ "$(sum "$R$XML_DST")" != "$xml_s" ]; then
      stage_copy "$BACKUP_DIR/permissions.xml" "$R$XML_DST" "$xml_s" &&
        mv "$R$XML_DST.new" "$R$XML_DST" || return 1
    fi
    [ "$(sum "$R$XML_DST")" = "$xml_s" ] || return 1
  else
    sync || return 1
    rm -rf "$R$APK_DIR" "$R$XML_DST" || return 1
  fi
  [ "$(installer_dirs)" = "$name" ] && good_layout && finish_transaction
}

fail_install() {
  rm -f "$R$APK_DST.new" "$R$XML_DST.new" 2>/dev/null
  restore_installer || unsafe "installer rollback could not be verified; backup kept"
  result failed 1
}

writable_system() {
  remount >/dev/null 2>&1
  touch "$R/system/.modavd-w" 2>/dev/null && rm -f "$R/system/.modavd-w"
}

case "$ACT" in
status)
  read_want
  check_state
  result "$STATE" 0
  ;;
install)
  lock_installer
  require_installer_boot
  [ ! -e "$PREVIOUS" ] || unsafe "an earlier installer transaction is pending"
  good_layout || unsafe "unexpected system installer layout before deployment"
  read_want
  [ -n "$4" ] && [ "$WANT_OPERATION" = "$4" ] || result bad-file 1
  SRC_APK="$D/InstallerXRevived.apk"
  SRC_XML="$D/privapp-permissions.xml"
  [ "$(sum "$SRC_APK")" = "$WANT_APK" ] || { echo "bad staged apk"; result bad-file 1; }
  [ "$(sum "$SRC_XML")" = "$WANT_XML" ] || { echo "bad staged xml"; result bad-file 1; }
  check_state
  if [ "$STATE" = installed ]; then
    rm -rf "$BACKUP_DIR" 2>/dev/null || echo "installer backup cleanup deferred"
    result unchanged 0
  fi
  if ! writable_system; then
    echo "/system is not writable"
    result not-writable 3
  fi
  backup_installer "$(installer_dirs)" || {
    [ ! -e "$PREVIOUS" ] || unsafe "installer backup could not be synced"
    result failed 1
  }
  for d in "$R$APK_DIR" "$R$XML_DIR"; do
    [ -d "$d" ] && continue
    mkdir -p "$d" && chown 0:0 "$d" && chmod 755 "$d" &&
      chcon u:object_r:system_file:s0 "$d" || fail_install
  done
  stage_copy "$SRC_APK" "$R$APK_DST" "$WANT_APK" &&
    stage_copy "$SRC_XML" "$R$XML_DST" "$WANT_XML" || fail_install
  if ! mv "$R$XML_DST.new" "$R$XML_DST" || ! mv "$R$APK_DST.new" "$R$APK_DST"; then
    echo "atomic rename failed"
    fail_install
  fi
  # Only remove stock installers after both new files are verified and synced so a partial failure never leaves zero installers.
  if [ "$(sum "$R$APK_DST")" != "$WANT_APK" ] || [ "$(sum "$R$XML_DST")" != "$WANT_XML" ]; then
    echo "post-move hash check failed"
    fail_install
  fi
  sync || fail_install
  if ! rm -rf "$R/system/priv-app/GooglePackageInstaller" "$R/system/priv-app/PackageInstaller" || native_present; then
    echo "remove stock installer failed"
    fail_install
  fi
  [ "$(installer_dirs)" = InstallerXRevived ] || fail_install
  finish_transaction || unsafe "installer deployment could not be synced"
  result installed 0
  ;;
check|recover)
  lock_installer
  require_installer_boot
  if [ -e "$PREVIOUS" ]; then
    [ "$ACT" = recover ] || unsafe "installer transaction is still pending"
    writable_system && restore_installer || unsafe "installer rollback could not be verified; backup kept"
    rm -f "$R$APK_DST.new" "$R$XML_DST.new" 2>/dev/null
  fi
  good_layout || unsafe "unexpected system installer layout"
  # A timed-out install might start after this check releases the lock. Invalidate its staged request first.
  [ -z "$D" ] || rm -f "$D/want.txt" || unsafe "could not invalidate the staged install"
  if [ "$ACT" = check ] && [ -n "$4" ] && [ -n "$5" ]; then
    WANT_APK=$4
    WANT_XML=$5
    check_state
    [ "$STATE" != installed ] || result installed 0
  fi
  result safe 0
  ;;
recover-stock)
  lock_installer
  require_installer_boot
  good_layout && native_present && [ ! -e "$R$APK_DST" ] && [ ! -e "$R$XML_DST" ] ||
    unsafe "offline recovery did not boot the stock system"
  cur=$(cmd overlay lookup com.android.settings "$OVERLAY_RES" 2>/dev/null | tr -d '\r' | head -1)
  if [ "$cur" = "$PKG" ]; then
    cmd overlay disable "$OVERLAY_ID" 2>&1
    cur=$(cmd overlay lookup com.android.settings "$OVERLAY_RES" 2>/dev/null | tr -d '\r' | head -1)
  fi
  if [ -z "$cur" ] || [ "$cur" = "$PKG" ]; then
    echo "PROTECTION cleanup-unverified"
  fi
  if [ -e "$BACKUP_DIR" ]; then
    archive=$(mktemp -d "$R/data/local/tmp/modavd-installerx-archive.XXXXXX") &&
      mv "$BACKUP_DIR" "$archive/backup" && sync || unsafe "installer backup could not be archived"
  fi
  [ -z "$D" ] || rm -f "$D/want.txt" || unsafe "could not invalidate the staged install"
  result safe 0
  ;;
postboot)
  [ -f "$R$APK_DST" ] || result absent 0
  # Protect InstallerX from being disabled in Android Settings (disabling the sole system installer causes
  # PackageManagerService.getRequiredInstallerLPr to crash system_server on the next cold boot). Shell-fabricated
  # overlays do not persist across reboot, so apply this idempotently on every boot.
  cur=$(cmd overlay lookup com.android.settings "$OVERLAY_RES" 2>/dev/null | tr -d '\r' | head -1)
  if [ "$cur" != "$PKG" ]; then
    fabricate=$(cmd overlay fabricate --target com.android.settings --name "$OVERLAY_NAME" "$OVERLAY_RES" string "$PKG" 2>&1)
    enabled=$(cmd overlay enable "$OVERLAY_ID" 2>&1)
    cur=$(cmd overlay lookup com.android.settings "$OVERLAY_RES" 2>/dev/null | tr -d '\r' | head -1)
    if [ "$cur" != "$PKG" ]; then
      printf '%s\n' "$fabricate" "$enabled" "PROTECTION failed"
    fi
  fi
  if [ -e "$R$NOTIFIED_MARKER" ]; then
    result marked 0
  fi
  pm grant "$PKG" android.permission.POST_NOTIFICATIONS >/dev/null 2>&1 || result failed 1
  mkdir -p "$R/data/local/tmp" 2>/dev/null
  touch "$R$NOTIFIED_MARKER" 2>/dev/null && sync
  result ok 0
  ;;
*)
  echo "unknown action: $ACT"
  result failed 1
  ;;
esac
