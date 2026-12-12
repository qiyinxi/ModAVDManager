#!/system/bin/sh
# modavd-dldisk.sh - a checkpoint disk under the download folder of games that
# fsync after every few KB. Run as root (adb shell su 0 sh ...).
#
#   daemon  one pass now (waits up to 20 s for the shared storage), then start
#           "watch" in the background unless it is already running
#   watch   loop: one pass every TICK seconds
#   once    one pass
#   off     stop the watcher; copy what the disks hold back into the plain
#           folders, unmount and delete them (the disk of a running game stays
#           until the next boot)
#   status  print current state
#
# Why: Arknights writes its resource packages 7 KB at a time and calls fsync
# after each piece. On /data every fsync is three write requests in a row, each
# a round trip to the host: about 8 MiB/s (ModAVD/ModAVD#35), 11 with the
# shorter round trip of modavd's QEMU arguments. With the folder on this disk:
# 73-95 MiB/s (11-10, as fast as the network and the unpacking allow).
#
# The disk: an ext4 image on /data, mounted through a loop device with
# data=journal and a commit every 3 s, and over it an overlayfs in "volatile"
# mode, mounted on the game's folder as apps see it. In that mode fsync
# returns at once and nothing is passed down; the ext4 below commits by
# itself every 3 s, and that commit does flush the image file into /data.
# So an fsync'ed byte reaches the host up to 3 s later than on /data. After
# a hard kill the journal is replayed and the whole folder is what it was at
# the last commit: file sizes, renames and the game's own index files all
# from the same moment, and the game resumes its downloads by file size as
# it always does. 11-10: three hard kills in the middle of a download, the
# game carried on each time and finished all 15 GB without an unpack error.
# A plain "do not wait for fsync" on /data cannot give that: there a file's
# size can be committed before its data (ModAVD/ModAVD#96, error 302).
#
# discard hands the blocks of deleted packages back to /data: without it the
# image grew to 13.5 GB for 8 MB of files and filled a 32 GB data disk.
#
# The disk of a game lives in $BASE/<short name>/, not <package name>: the toybox losetup of the guest refuses an
# image path of more than 63 bytes, and the one of com.hypergryph.arknights.bilibili was 70 (ModAVD/ModAVD#473).
#
# What a pass does for each entry of LIST (package:folder below the package's
# Android/data directory:short name of the disk's directory), never while a process of the package is running:
#   - package not installed: remove its disk, if any;
#   - folder missing (never started, or app data cleared): what an old image
#     holds belongs to an earlier life of the app, so it goes; the folder is
#     made the way the system makes it for the app (owner, ext_data_rw, 2770);
#   - folder holds a download that began without the disk: leave the game
#     alone, remove a stale disk; the disk comes once that download is done;
#   - otherwise: make the image if missing, mount both layers.
# Failing to make or mount the disk of a game three times (this boot) ends the tries for that game until the next boot:
# otherwise a failure that stays would make a 16 GB image and run mke2fs every TICK for ever. The game then downloads
# into its plain folder, status says why, and a success clears the count (ModAVD/ModAVD#473).
# The watcher repeats this, so a game installed after boot gets its disk
# before its first start, and a mount lost with the shared storage (framework
# restart) comes back. A disk found under the package name (before the short names) is moved to its new directory
# first, with the download that was in it.

R=${MODAVD_DLDISK_ROOT:-}
TAG=modavd-dldisk
BASE=$R/data/local/tmp/$TAG
MEDIA=$R/data/media/0/Android/data
VIEW=$R/mnt/user/0/emulated/0/Android/data
MI=$R/proc/self/mountinfo
# Endfield uses the same downloader: same folder, same 8 KB writes (11-15: 15700 write calls for 124 MB in 10 s,
# 5.5 times that written to the data disk). Its packages are up to 1.6 GB each, two at a time.
LIST="com.hypergryph.arknights:files/HGGameUpdate/HGDownload:ak com.hypergryph.arknights.bilibili:files/HGGameUpdate/HGDownload:akb com.hypergryph.endfield:files/HGGameUpdate/HGDownload:ef"
SIZE=16G
MIN_FREE_KB=2097152
TICK=3
MAX_FAILS=3

say() { echo "$TAG: $*"; /system/bin/log -t $TAG "$*" 2>/dev/null; }

# note <package> <text>: say it when it changes; status prints the latest
note() {
    f=$BASE/.$1.note
    [ "$(cat "$f" 2>/dev/null)" = "$2" ] && return 0
    mkdir -p "$BASE" && echo "$2" > "$f"
    say "$1: $2"
}

# count_fail <package> <what failed>: one more failure of the disk of this game this boot; the third ends the tries
count_fail() {
    f=$BASE/.$1.fails
    n=$(cat "$f" 2>/dev/null)
    n=$(( ${n:-0} + 1 ))
    mkdir -p "$BASE" && echo "$n" > "$f"
    [ "$n" -ge $MAX_FAILS ] && note "$1" "the disk failed $MAX_FAILS times, no more tries until the next boot (last: $2)"
    return 0
}
gave_up() { [ "$(cat "$BASE/.$1.fails" 2>/dev/null || echo 0)" -ge $MAX_FAILS ]; }

mounted() { grep -q " ${1#$R} " "$MI" 2>/dev/null; }
read_only() { grep " ${1#$R} " "$MI" 2>/dev/null | grep -q " ro[, ]"; }
uid_of() { stat -c %u "$R/data/data/$1" 2>/dev/null; }
running() { [ -n "$(pgrep -u "$1" 2>/dev/null | head -1)" ]; }
loop_of() { losetup -a 2>/dev/null | grep -F "${1#$R}" | head -1 | cut -d: -f1; }
label_of() { ls -Zd "$1" 2>/dev/null | cut -d' ' -f1; }
# a message of a failed command on one line
flat() { printf '%s' "$1" | tr '\n\r' '  '; }
# files other than the index the game keeps at the top of the folder
busy() { [ -n "$(find "$1" -type f ! -path "$1/index.json" 2>/dev/null | head -1)" ]; }

# mkpath <package> <folder> <uid>
mkpath() {
    c=$(label_of "$MEDIA")
    [ -n "$c" ] || return 1
    p=$MEDIA
    for seg in $1 $(echo "$2" | tr / ' '); do
        p=$p/$seg
        [ -d "$p" ] && continue
        mkdir "$p" && chown "$3:1078" "$p" && chmod 2770 "$p" && chcon "$c" "$p" || return 1
    done
}

# drop <directory name>: unmount and delete a disk; fails while something still uses it
drop() {
    dd=$BASE/$1
    [ -d "$dd" ] || return 0
    v=$(cat "$dd/view" 2>/dev/null)
    if [ -n "$v" ] && mounted "$v"; then umount "$v" || return 1; fi
    if mounted "$dd/inner"; then umount "$dd/inner" || return 1; fi
    l=$(loop_of "$dd/dl.img")
    [ -n "$l" ] && losetup -d "$l" 2>/dev/null
    rm -rf "$dd"
}

# open_image <directory name>: the image mounted on its inner directory (journal replay included); what the failed
# command said is left in OPEN_ERR
open_image() {
    dd=$BASE/$1
    OPEN_ERR=
    mounted "$dd/inner" && return 0
    l=$(loop_of "$dd/dl.img")
    if [ -z "$l" ]; then
        l=$(losetup -f -s "$dd/dl.img" 2>&1) || { OPEN_ERR=$(flat "$l"); return 1; }
    fi
    if ! err=$(mount -t ext4 -o noatime,data=journal,commit=3,discard "$l" "$dd/inner" 2>&1); then
        OPEN_ERR=$(flat "$err")
        return 1
    fi
}

# migrate <package> <directory name>: a disk made under the package name moves to its short directory, the download
# in it with it. Fails while the old disk cannot be let go (still under the game's folder, or its image does not
# unmount): the caller then leaves this game alone for the pass, so no second disk is made beside the old one.
migrate() {
    old=$BASE/$1; new=$BASE/$2
    [ -d "$old" ] || return 0
    v=$(cat "$old/view" 2>/dev/null)
    if [ -n "$v" ] && mounted "$v"; then return 1; fi
    if mounted "$old/inner"; then umount "$old/inner" || return 1; fi
    if [ -d "$new" ]; then
        # the new one rules
        drop "$1" && say "$1: the old disk directory is removed"
        return 0
    fi
    l=$(loop_of "$old/dl.img")
    [ -n "$l" ] && losetup -d "$l" 2>/dev/null
    if ! mv "$old" "$new"; then say "$1: cannot move the disk to ${new#$R}"; return 1; fi
    say "$1: the disk moved to ${new#$R}"
    return 0
}

setup() {
    pkg=$1; rel=$2; sn=$3
    migrate "$pkg" "$sn" || return 0
    d=$BASE/$sn; img=$d/dl.img; in=$d/inner
    lower=$MEDIA/$pkg/$rel; view=$VIEW/$pkg/$rel
    uid=$(uid_of "$pkg")
    if [ -z "$uid" ]; then
        # no disk to remove (the image failed and its directory went): still forget the failures, a reinstall starts afresh
        [ -d "$d" ] || { rm -f "$BASE/.$pkg.note" "$BASE/.$pkg.fails"; return 0; }
        drop "$sn" && rm -f "$BASE/.$pkg.note" "$BASE/.$pkg.fails" && say "$pkg: not installed any more, disk removed"
        return 0
    fi
    gave_up "$pkg" && return 0
    if mounted "$view"; then
        # still good unless the app's data was cleared under it or the image went read-only on an error
        if [ -d "$lower" ] && ! read_only "$in"; then note "$pkg" "on its disk"; return 0; fi
        running "$uid" && return 0
        drop "$sn" || return 0
    fi
    running "$uid" && return 0
    [ -d "$VIEW" ] || return 0
    if [ ! -d "$lower" ]; then
        drop "$sn" || return 0
        mkpath "$pkg" "$rel" "$uid" || { note "$pkg" "cannot make ${lower#$R}"; return 0; }
    elif busy "$lower"; then
        drop "$sn" || return 0
        note "$pkg" "a download is under way in the plain folder, the disk comes when it is done"
        return 0
    fi
    kept=kept
    if [ -f "$img" ] && tune2fs -l "$img" 2>/dev/null | grep -q "^Filesystem state:.*error"; then
        say "$pkg: the image has file system errors, starting a new one"
        drop "$sn" || return 0
    fi
    if [ ! -f "$img" ]; then
        free=$(df -k "$R/data" 2>/dev/null | awk 'NR == 2 { print $4 }')
        if [ "${free:-0}" -lt $MIN_FREE_KB ]; then note "$pkg" "less than 2 GB free on /data, no disk"; return 0; fi
        mkdir -p "$in" && truncate -s $SIZE "$img" && chmod 600 "$img" &&
            mke2fs -F -q -t ext4 -b 4096 -m 0 -J size=512 "$img" > /dev/null 2>&1 || {
            rm -rf "$d"; note "$pkg" "cannot make the image"; count_fail "$pkg" "cannot make the image"; return 0; }
        kept=new
    fi
    if ! open_image "$sn"; then
        # the game downloads again what was in flight
        say "$pkg: the image does not mount (${OPEN_ERR:-no message}), starting a new one"
        drop "$sn"
        count_fail "$pkg" "the image does not mount (${OPEN_ERR:-no message})"
        return 0
    fi
    mkdir -p "$in/lower" "$in/upper" "$in/work" || return 0
    o=$(stat -c %u:%g "$lower"); m=$(stat -c %a "$lower"); c=$(label_of "$lower")
    for x in "$in/lower" "$in/upper"; do
        chown "$o" "$x" && chmod "$m" "$x" && chcon "$c" "$x" || { note "$pkg" "cannot label the disk"; umount "$in"; count_fail "$pkg" "cannot label the disk"; return 0; }
    done
    # a volatile overlay refuses to mount again while this marker of its last mount is there; what is under it is
    # the journalled ext4, consistent after any stop
    rm -rf "$in/work/work/incompat"
    echo "$view" > "$d/view"
    if err=$(mount -t overlay overlay -o "lowerdir=$in/lower,upperdir=$in/upper,workdir=$in/work,volatile" "$view" 2>&1); then
        rm -f "$BASE/.$pkg.fails"
        note "$pkg" "on its disk"
        say "$pkg: disk mounted ($kept image)"
    else
        umount "$in"
        msg="cannot mount the disk on ${view#$R} ($(flat "$err"))"
        note "$pkg" "$msg"
        count_fail "$pkg" "$msg"
    fi
}

pass() {
    mkdir -p "$BASE" || return 1
    # one pass at a time (daemon and watch can meet); a lock older than a minute is a leftover
    if ! mkdir "$BASE/.lock" 2>/dev/null; then
        [ -n "$(find "$BASE/.lock" -maxdepth 0 -mmin +1 2>/dev/null)" ] && rmdir "$BASE/.lock" 2>/dev/null
        return 0
    fi
    for e in $LIST; do
        rest=${e#*:}
        setup "${e%%:*}" "${rest%%:*}" "${rest#*:}"
    done
    rmdir "$BASE/.lock"
}

watchers() { pgrep -f "$TAG.sh watch"; }

case "$1" in
daemon)
    if [ -z "$(watchers)" ]; then
        # first call of this boot: nothing of the last boot is running any more
        rmdir "$BASE/.lock" 2>/dev/null
        rm -f "$BASE"/.*.note "$BASE"/.*.fails 2>/dev/null
    fi
    i=0
    while [ ! -d "$VIEW" ] && [ $i -lt 20 ]; do sleep 1; i=$((i + 1)); done
    pass
    [ -n "$(watchers)" ] || { nohup setsid sh "$0" watch > /dev/null 2>&1 & }
    i=0
    while [ $i -lt 10 ] && [ -z "$(watchers)" ]; do sleep 0.1; i=$((i + 1)); done
    ;;
watch)
    for p in $(watchers); do
        [ "$p" -lt $$ ] && exit 0
    done
    while true; do
        sleep $TICK
        pass
    done
    ;;
once)
    pass
    ;;
off)
    for p in $(watchers); do [ "$p" != "$$" ] && kill "$p"; done
    rmdir "$BASE/.lock" 2>/dev/null
    for e in $LIST; do
        pkg=${e%%:*}; rest=${e#*:}; rel=${rest%%:*}; sn=${rest#*:}
        migrate "$pkg" "$sn" || { say "$pkg: disk in use, kept"; continue; }
        d=$BASE/$sn; lower=$MEDIA/$pkg/$rel
        [ -d "$d" ] || { rm -f "$BASE/.$pkg.note" "$BASE/.$pkg.fails"; continue; }
        uid=$(uid_of "$pkg")
        if [ -n "$uid" ] && running "$uid"; then
            say "$pkg: running, its disk stays until the next boot"
            continue
        fi
        # hand the downloads in flight back to the plain folder
        if [ -n "$uid" ] && [ -d "$lower" ] && [ -f "$d/dl.img" ] && open_image "$sn" &&
            [ -n "$(find "$d/inner/upper" -mindepth 1 2>/dev/null | head -1)" ]; then
            v=$(cat "$d/view" 2>/dev/null)
            if [ -n "$v" ] && mounted "$v"; then umount "$v" || { say "$pkg: disk in use, kept"; continue; }; fi
            cp -a "$d/inner/upper/." "$lower/" || { say "$pkg: could not copy the downloads back, disk kept"; continue; }
        fi
        drop "$sn" && rm -f "$BASE/.$pkg.note" "$BASE/.$pkg.fails" && say "$pkg: disk removed"
    done
    ;;
status)
    echo "watchers: $(watchers | tr '\n' ' ')"
    for e in $LIST; do
        pkg=${e%%:*}
        if [ -z "$(uid_of "$pkg")" ]; then echo "$pkg: not installed"; continue; fi
        echo "$pkg: $(cat "$BASE/.$pkg.note" 2>/dev/null || echo "nothing done yet")"
    done
    ;;
*)
    echo "usage: $0 daemon|watch|once|off|status"
    exit 2
    ;;
esac
