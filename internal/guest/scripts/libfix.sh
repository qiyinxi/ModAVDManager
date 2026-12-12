#!/system/bin/sh
# libfix.sh - bind-mount patched copies of guest libraries over the image's own and restart zygote once, so that every
# app gets them (zygote preloads the Vulkan driver and loads the ARM translation layer before it forks any app). Run
# as root by modavd (internal/emu/guestfix.go, ModAVD/ModAVD#131):
#   sh libfix.sh mount  <target> <cache> <upload> <orig sha256> <fix sha256> [<target> <cache> <upload> <orig> <fix>]...
#   sh libfix.sh revert <target> <fix sha256> [<target> <fix sha256>]...
#   sh libfix.sh bake   [image=<id>] <target> <cache> <orig sha256> <fix sha256> [<target> <cache> <orig> <fix>]...
#   sh libfix.sh unbake <target> [<target>]...
# The patched files are made on the host from the image's own libraries (internal/vkfix, internal/ndkfix) and never
# shipped. mount never writes the image: a mount lasts until the guest shuts down, revert takes it away sooner.
#
# bake writes the patched copy into the instance's own system / vendor overlay (only an instance booted with a writable
# system image has one: the execution bridge's), so that the next boots find the image's file patched (IMAGE_PATCHED)
# and need neither the mount nor the zygote restart (ModAVD/ModAVD#520). What it wrote is recorded next to the
# overlay's upper directory, in <upper>/../modavd-libfix.baked, one line "<target> <fix> <orig> <image id>": the record
# is how mount and unbake tell our files from anything else in the overlay, and it goes with the overlay. bake writes
# through a second, plain bind mount of the overlay. It writes a new file next to the target (.<name>.modavd-new) with
# the target's SELinux label, checks it and syncs; then it takes this boot's bind of the fix off the target (nothing
# can be renamed onto a mount point; lazily, so what has it open keeps it) and renames the new file over the target,
# which is the same fix. A write cut short (no space, power off) leaves the file that was there whole for the next
# cold boot. <orig> - is a file the image does not have (the manager's
# init script for direct chaining): written without a mount this boot, labelled like the files next to it, and left
# alone when the image has one after all. Its lines:
#   BAKED <sha256>           written now          BAKED_ALREADY      the overlay has it already
#   NO_OVERLAY               no writable overlay  SKIPPED <why> ...  left alone (cache, upper not ours, image, unbaked)
#   FAILED <step> ...        remount / record / write did not take (a record that did not take leaves the record and
#                            the library as they were; after a write that did not, the record line stays and the next
#                            mount mounts over it)
# unbake deletes our files from the upper directory itself (through the overlay a delete would leave a whiteout that
# hides the image's file too) and their record lines: "<target> UNBAKED", NOT_BAKED, or FAILED delete (the file is
# still there: the record line stays, for the next try). The running boot keeps what it has opened; the next boot sees
# the image's file. A target unbaked in this boot is not baked again before the next one (the overlay may still show
# the deleted file): /dev/.modavd-libfix-unbaked lists them.
#
# mount knows our baked files: a record whose image id or original differs (another image) is unbaked and the target
# left alone this boot (SKIPPED baked, or FAILED delete when the file stays); one with another fix (a manager update,
# a switch in modavd.toml) prints "<target> BAKED_OLD <its fix>" and is mounted over like the image's original, for
# bake to rewrite after the boot.
#
# Each patched copy stays in its <cache> (in /data/local/tmp) for the next boots. The cache is relabelled like
# <target>, which adb cannot write any more, so the host uploads to <upload> and the script takes that in.
#
# mount prints one line per library, "<target> <STATUS> [details]":
#   ALREADY <sha256>         something is mounted over it this boot already (its hash follows): left alone
#   ABSENT                   the image has no such file: nothing to do
#   IMAGE_PATCHED            the image's own file already is the patched one: nothing to do
#   SKIPPED image <sha256>   the image's file has an unexpected hash: left alone
#   SKIPPED patched <sha256> the cached copy was bad: removed, not mounted; the next run asks for an upload
#   NEED_UPLOAD              no valid cached copy: upload the patched file to <upload> and run again
#   READY                    could be mounted, but another library waits for its upload: not mounted this run
#   MOUNTED <sha256>         mounted now
#   FAILED <step> ...        chcon / mount did not take: nothing left mounted over it
# A first, read-only round checks them all (taking a valid upload into the cache is its only write); while any says
# NEED_UPLOAD the run mounts none. So whatever is mounted is mounted in the same run as the zygote restart: a mount
# without the restart would leave zygote on the old file while mountinfo already says mounted. The last line is
# RESTARTED (something was mounted, zygote restarted once) or UNCHANGED.
#
# revert unmounts the patched copy (<fix sha256>) from <target>: "<target> REVERTED <sha256 now>", NOT_MOUNTED,
# OTHER <sha256> (something else is mounted there: left alone) or FAILED umount; the last line as above. The unmount
# is lazy (processes that have the patched file mapped keep it until they end, and the zygote restart ends them).
#
# MODAVD_LIBFIX_ROOT prefixes every absolute path (tests only; unset in the guest).
R=${MODAVD_LIBFIX_ROOT:-}
MI=$R/proc/self/mountinfo

sum() { sha256sum "$R$1" 2>/dev/null | cut -d' ' -f1; }
rsum() { sha256sum "$1" 2>/dev/null | cut -d' ' -f1; }
label() { ls -Z "$R$1" 2>/dev/null | cut -d' ' -f1; }
lsz() { ls -Z "$1" 2>/dev/null | cut -d' ' -f1; }
mounted() { grep -qF " $1 " "$MI"; }

finish() {
  if [ "$1" = 1 ]; then setprop ctl.restart zygote; echo RESTARTED; else echo UNCHANGED; fi
  exit 0
}

UNBAKED=$R/dev/.modavd-libfix-unbaked
SIDE=$R/mnt/modavd-libfix

# overlay <target>: sets mp (the mount point of the overlay <target> is in), up (its upper directory) and rec (our
# record next to it); 1 when <target> is in no overlay with an upper directory.
overlay() {
  mp= up=
  while read -r _ _ _ _ m _ rest; do
    case "$rest" in "- overlay "* | *" - overlay "*) ;; *) continue ;; esac
    case "$1" in "$m"/*) ;; *) continue ;; esac
    [ ${#m} -gt ${#mp} ] || continue
    u=${rest##*upperdir=}
    [ "$u" = "$rest" ] && continue
    mp=$m up=${u%%,*}
  done < "$MI"
  [ -n "$up" ] || return 1
  rec=$R${up%/upper}/modavd-libfix.baked
  return 0
}

# baked <target>: our record line's fix, orig and image id after the target ("" when not ours); overlay first.
baked() {
  [ -f "$rec" ] || return 0
  while read -r a rest; do [ "$a" = "$1" ] && { echo "$rest"; break; }; done < "$rec"
}

# rewrite <target> [<line>]: the record without <target>'s line, plus <line>, in one step: the whole new record is
# written next to it, read back and synced, then renamed over it (no record left when it would be empty). A write
# cut short anywhere leaves the old record as it was: 1 then. Overlay first.
rewrite() {
  new=$([ -f "$rec" ] && while read -r a rest; do [ "$a" = "$1" ] || echo "$a $rest"; done < "$rec"; [ -n "$2" ] && echo "$2")
  if [ -z "$new" ]; then rm -f "$rec.tmp" "$rec"; [ ! -e "$rec" ]; return; fi
  printf '%s\n' "$new" > "$rec.tmp" && [ "$(cat "$rec.tmp")" = "$new" ] && sync && mv -f "$rec.tmp" "$rec" && return 0
  rm -f "$rec.tmp"
  return 1
}

# drop <target>: takes its line out of the record (rewrite).
drop() { rewrite "$1"; }

# claim <target> <fix> <orig>: our record line for it, in place of the one it had, written before the file (a write
# cut short is still ours); 1, record unchanged, when that did not take.
claim() { rewrite "$1" "$1 $2 $3 $IMG"; }

# unbake_one <target>: deletes our file in the upper directory itself and then the record line (overlay first); 1,
# record kept for the next try, when the file is still there or the record could not be rewritten.
unbake_one() {
  rm -f "$R$up${1#"$mp"}"
  [ -e "$R$up${1#"$mp"}" ] && return 1
  drop "$1" || return 1
  echo "$1" >> "$UNBAKED"
}

IMG=-
case $2 in image=*) IMG=${2#image=}; a=$1; shift 2; set -- "$a" "$@" ;; esac

case $1 in
mount)
  shift
  [ $# -gt 0 ] && [ $(($# % 5)) -eq 0 ] || { echo "usage: libfix.sh mount [image=<id>] (<target> <cache> <upload> <orig> <fix>)..."; exit 2; }
  need=0
  ready=
  while [ $# -ge 5 ]; do
    t=$1 c=$2 u=$3 o=$4 f=$5
    shift 5
    if mounted "$t"; then echo "$t ALREADY $(sum "$t")"; continue; fi
    [ -e "$R$t" ] || { echo "$t ABSENT"; continue; }
    cur=$(sum "$t")
    b=
    overlay "$t" && b=$(baked "$t")
    if [ -n "$b" ] && [ ! -e "$R$up${t#"$mp"}" ]; then drop "$t"; b=; fi
    if [ -n "$b" ]; then
      bf=${b%% *} bi=${b##* } bo=${b#* }; bo=${bo%% *}
      if [ "$bo" != "$o" ] || [ "$bi" != "$IMG" ]; then
        if unbake_one "$t"; then
          echo "$t SKIPPED baked $bf for image $bi (unbaked: the next boot has the image's own)"
        else
          echo "$t FAILED delete baked $bf for image $bi"
        fi
        continue
      fi
      if [ "$bf" = "$f" ] && [ "$cur" = "$f" ]; then echo "$t IMAGE_PATCHED"; continue; fi
      echo "$t BAKED_OLD $bf"
      cur=$o
    fi
    [ "$cur" = "$f" ] && { echo "$t IMAGE_PATCHED"; continue; }
    [ "$cur" = "$o" ] || { echo "$t SKIPPED image $cur"; continue; }
    if [ "$(sum "$c")" != "$f" ]; then
      [ "$(sum "$u")" = "$f" ] || { rm -f "$R$u"; echo "$t NEED_UPLOAD"; need=1; continue; }
      rm -f "$R$c"; cp "$R$u" "$R$c"; rm -f "$R$u"
    fi
    got=$(sum "$c")
    [ "$got" = "$f" ] || { rm -f "$R$c"; echo "$t SKIPPED patched $got"; continue; }
    ready="$ready $t $c $f"
  done
  if [ $need = 1 ]; then
    set -- $ready
    while [ $# -ge 3 ]; do echo "$1 READY"; shift 3; done
    finish 0
  fi
  changed=0
  set -- $ready
  while [ $# -ge 3 ]; do
    t=$1 c=$2 f=$3
    shift 3
    l=$(label "$t")
    chmod 644 "$R$c"
    chcon "$l" "$R$c"
    now=$(label "$c")
    [ -n "$l" ] && [ "$now" = "$l" ] || { echo "$t FAILED chcon $l -> $now"; continue; }
    mount --bind "$R$c" "$R$t"
    got=$(sum "$t")
    if [ "$got" != "$f" ]; then
      mounted "$t" && umount "$R$t"
      echo "$t FAILED mount $got"
      continue
    fi
    echo "$t MOUNTED $got"
    changed=1
  done
  finish $changed
  ;;
bake)
  shift
  [ $# -gt 0 ] && [ $(($# % 4)) -eq 0 ] || { echo "usage: libfix.sh bake [image=<id>] (<target> <cache> <orig> <fix>)..."; exit 2; }
  todo=
  while [ $# -ge 4 ]; do
    t=$1 c=$2 o=$3 f=$4
    shift 4
    overlay "$t" || { echo "$t NO_OVERLAY"; continue; }
    grep -qxF "$t" "$UNBAKED" 2>/dev/null && { echo "$t SKIPPED unbaked this boot"; continue; }
    U=$R$up${t#"$mp"}
    b=$(baked "$t")
    if [ -n "$b" ]; then
      [ "$b" = "$f $o $IMG" ] && [ "$(rsum "$U")" = "$f" ] && { echo "$t BAKED_ALREADY"; continue; }
    elif [ -e "$U" ]; then
      echo "$t SKIPPED upper $(rsum "$U")"; continue
    elif [ "$o" = - ] && [ -e "$R$t" ]; then
      echo "$t SKIPPED image $(sum "$t")"; continue
    fi
    [ "$(sum "$c")" = "$f" ] || { echo "$t SKIPPED cache"; continue; }
    # this boot has our fix mounted over the target (mount found the image's original there before it mounted), or
    # took that mount off when it put the fix into the upper directory; a new file, <orig> -, is not mounted: the image
    # has none
    [ "$o" = - ] || { [ "$(sum "$t")" = "$f" ] && { mounted "$t" || [ "$(rsum "$U")" = "$f" ]; }; } ||
      { echo "$t SKIPPED not mounted"; continue; }
    todo="$todo $t $c $o $f $mp $up"
  done
  [ -n "$todo" ] || { echo DONE; exit 0; }
  out=$(remount 2>&1) || { set -- $todo; while [ $# -ge 6 ]; do echo "$1 FAILED remount $(echo $out | tail -c 200)"; shift 6; done; echo DONE; exit 0; }
  set -- $todo
  while [ $# -ge 6 ]; do
    t=$1 c=$2 o=$3 f=$4 mp=$5 up=$6
    shift 6
    rec=$R${up%/upper}/modavd-libfix.baked
    U=$R$up${t#"$mp"}
    l=$(label "$t")
    # a new file takes the label of the files next to it
    [ "$o" = - ] && for s in "$R${t%/*}"/*; do [ -f "$s" ] && { l=$(lsz "$s"); break; }; done
    # the record first, or nothing: a library whose line did not take is not replaced
    claim "$t" "$f" "$o" || { echo "$t FAILED record"; continue; }
    mkdir -p "$SIDE"
    if ! mount --bind "$R$mp" "$SIDE"; then echo "$t FAILED bind"; continue; fi
    w=$SIDE${t#"$mp"}
    n=${w%/*}/.${w##*/}.modavd-new
    mkdir -p "${w%/*}"
    # a new file next to it, checked and on disk before one rename puts it in place: a write cut short (no space,
    # power off) leaves the file that was there whole, and the next cold boot's first zygote never maps half a library.
    # Nothing can be renamed onto a mount point, so this boot's bind of the fix comes off right before (lazily: what
    # has it open keeps it); the file there afterwards is the same fix.
    rm -f "$n"
    um= ok=
    if cat "$R$c" > "$n" && chmod 644 "$n" && { [ "$(lsz "$n")" = "$l" ] || chcon "$l" "$n"; } &&
      [ "$(rsum "$n")" = "$f" ] && [ "$(lsz "$n")" = "$l" ] && sync; then
      mounted "$t" && umount -l "$R$t" && um=1
      # the rename did not take: the bind goes back on, so this boot runs as before
      if mv -f "$n" "$w"; then ok=1; elif [ -n "$um" ]; then mount --bind "$R$c" "$R$t"; fi
    fi
    [ -n "$ok" ] || rm -f "$n"
    sync
    umount "$SIDE"
    rmdir "$SIDE" 2>/dev/null
    got=$(rsum "$U") now=$(lsz "$U")
    if [ "$got" = "$f" ] && [ -n "$l" ] && [ "$now" = "$l" ]; then echo "$t BAKED $got"; else echo "$t FAILED write $got $now"; fi
  done
  echo DONE
  ;;
unbake)
  shift
  [ $# -gt 0 ] || { echo "usage: libfix.sh unbake <target>..."; exit 2; }
  for t in "$@"; do
    if ! overlay "$t" || [ -z "$(baked "$t")" ]; then echo "$t NOT_BAKED"
    elif unbake_one "$t"; then echo "$t UNBAKED"
    else echo "$t FAILED delete"; fi
  done
  sync
  echo DONE
  ;;
revert)
  shift
  [ $# -gt 0 ] && [ $(($# % 2)) -eq 0 ] || { echo "usage: libfix.sh revert (<target> <fix>)..."; exit 2; }
  changed=0
  while [ $# -ge 2 ]; do
    t=$1 f=$2
    shift 2
    mounted "$t" || { echo "$t NOT_MOUNTED"; continue; }
    cur=$(sum "$t")
    [ "$cur" = "$f" ] || { echo "$t OTHER $cur"; continue; }
    umount -l "$R$t"
    if mounted "$t"; then echo "$t FAILED umount"; continue; fi
    echo "$t REVERTED $(sum "$t")"
    changed=1
  done
  finish $changed
  ;;
*)
  echo "usage: libfix.sh mount|revert|bake|unbake ..."
  exit 2
  ;;
esac
