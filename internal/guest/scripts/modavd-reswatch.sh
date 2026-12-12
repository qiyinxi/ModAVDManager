#!/system/bin/sh
# modavd-reswatch.sh - watches the resource index and manifests of Arknights and, when the game reports that it
# cannot load them, logs what those files hold at that very moment. Read-only. Run as root (adb shell su 0 sh ...).
#
#   daemon         start "watch" and "errwatch" in the background unless they are already running; the first
#                  pass of a watcher started anew logs every file once (the baseline)
#   watch          loop: one pass every TICK seconds
#   errwatch       loop: while a game on LIST is installed, read the Unity errors from logcat and record the scene
#                  on a resource error ("readlog" again whenever logcat ends)
#   once           one pass
#   readlog        one logcat session of errwatch: ends when logcat ends (tests, by hand)
#   onlog <line>   handle one logcat line as errwatch does
#   onerror <pkg>  record the scene of <pkg> now (the rate limit applies)
#   off            stop all of the above, the logcat readers included
#   status         print the watchers and what is watched per package
#
# Why (ModAVD/ModAVD#89): now and then Arknights fails about 3 s after START on its title page ("[ResourceManager]
# Init failed", DoReloadAllMainAssets in the stack), takes its local resources for invalid and downloads all 14 GB
# again at the next start. Once in dozens of starts here, 3 in 6 for one user; the cause is unknown. The first open
# question is whether the game read wrong bytes (the emulator's storage path: page cache, FUSE, the disk) or right
# bytes it did not accept (the game itself); the second, when the index or the lists were last changed.
#
# A pass stats each file (cheap) and logs a line only when its size, mtime (with its fraction), inode or ctime
# changed, or it appeared or went: then with its md5 and what it was before, so the log shows when each was last
# written. The md5 is taken only then (a 36 MB index takes some tenths of a second), and the state file is rewritten
# only then. The scene, at the game's error: every file as /data/media, the FUSE view and the game's own mount
# namespace see it (all stat'ed first, then the md5s, the manifests before the indexes), each compared with the last
# pass and the views with each other; on any difference, or a file /data/media cannot read, the page cache is dropped
# and the md5 taken again from /data/media (gone then: the cached pages were bad; still there: it is on the disk).
# Then the memory state and the end of the kernel log.
#
# The files, below /data/media/0/Android/data/<package>/files/ of each package on LIST that is installed:
# Bundles/*.idx (every one there), Bundles/hot_update_list.json, Bundles/persistent_res_list.json. Nothing is
# written there or into the game's other folders; the state of the passes is kept in BASE. The download disk of
# modavd-dldisk.sh sits on HGGameUpdate/HGDownload of the FUSE view and has nothing to do with these files.
#
# Each logcat line goes through log -t $TAG, at most MAXLINE bytes. The scene starts with
# "<package> Init failed scene begin" and ends with "<package> Init failed scene end (took N ms)", whichever of the
# two messages set it off, at most once per package in GAP seconds of one boot.

R=${MODAVD_RESWATCH_ROOT:-}
TAG=modavd-reswatch
BASE=$R/data/local/tmp/$TAG
MEDIA=$R/data/media/0/Android/data
FUSE=$R/mnt/user/0/emulated/0/Android/data
# both packages keep the same set of resource files
LIST="com.hypergryph.arknights com.hypergryph.arknights.bilibili"
FIXED="Bundles/hot_update_list.json Bundles/persistent_res_list.json"
TICK=3
GAP=10
MAXLINE=1000
# -T 1: start at the end of the buffer instead of reading the whole of it again (the one line it repeats, and the
# line repeated after a restart, are recognised by .lastline); -b main: an app's own log, where Unity writes (logd
# then sends this reader nothing of system, crash and the rest); -s Unity:E: Unity's errors only (that filter is
# logcat's, every line of the main buffer still reaches it)
LOGCAT_ARGS="-v threadtime -b main -T 1 -s Unity:E"

say() {
    _m="$*"
    [ ${#_m} -gt $MAXLINE ] && _m=$(printf '%s' "$_m" | cut -c 1-$MAXLINE)
    echo "$TAG: $_m"
    /system/bin/log -t $TAG "$_m" 2>/dev/null
}

installed() { [ -d "$R/data/data/$1" ]; }
anyinstalled() {
    for _q in $LIST; do installed "$_q" && return 0; done
    return 1
}
uid_of() { stat -c %u "$R/data/data/$1" 2>/dev/null; }
cmd_of() { { tr '\0' '\n' < "$R/proc/$1/cmdline"; } 2>/dev/null | head -n 1; }
# stat_of <file>: "<size> <mtime> <id>", the id being <mtime with its fraction>/<inode>/<ctime>; nothing if it cannot
# be stat'ed. Size and whole-second mtime alone miss a rewrite to the same size within the same second (or a pass
# falling between two writes), and the scene would then take the new content for bytes gone bad; the fraction of the
# mtime, a new inode (written elsewhere and renamed over) or a new ctime show it.
stat_of() {
    _o=$(stat -c '%s %Y %i %Z %y' "$1" 2>/dev/null) || return 0
    [ -n "$_o" ] || return 0
    set -f; set -- $_o; set +f
    # %y: <date> <hh:mm:ss.fraction> <zone>
    _n=${6#*.}
    [ "$_n" = "$6" ] && _n=0
    echo "$1 $2 $2.$_n/$3/$4"
}
# md5_of <file>: the md5, or "unreadable(<md5sum's error>)" in one word: a read error (EIO) is part of what the
# scene is after and must not look like a permission problem
md5_of() {
    if _s=$(md5sum "$1" 2>&1) && [ -n "$_s" ]; then
        echo "${_s%% *}"
        return 0
    fi
    _e=$(printf '%s\n' "$_s" | head -n 1)
    _e=${_e##*: }
    echo "unreadable($(printf '%s' "${_e:-no output}" | tr -c 'A-Za-z0-9/._-' '_' | cut -c 1-60))"
}

# uptime in s and in 1/100 s (monotonic: the rate limit and the time a scene took)
uptime_s() { _u=$(cut -d' ' -f1 "$R/proc/uptime" 2>/dev/null); echo "${_u%.*}" | sed 's/^0*\([0-9]\)/\1/'; }
uptime_cs() {
    _u=$(cut -d' ' -f1 "$R/proc/uptime" 2>/dev/null)
    case "$_u" in *.*) echo "${_u%.*}${_u#*.}" | sed 's/^0*\([0-9]\)/\1/' ;; *) echo 0 ;; esac
}

# main_pid <package>: the game's main process (its uid, command line exactly the package name); nothing if none
main_pid() {
    _u=$(uid_of "$1")
    [ -n "$_u" ] || return 0
    for _p in $(pgrep -u "$_u" 2>/dev/null); do
        [ "$(cmd_of "$_p")" = "$1" ] && { echo "$_p"; return 0; }
    done
}

# names_of <package>: the watched files, relative to files/: those there now, the fixed ones, those of the last pass
names_of() {
    {
        for _f in "$MEDIA/$1/files"/Bundles/*.idx; do [ -e "$_f" ] && echo "${_f#"$MEDIA/$1/files/"}"; done
        for _f in $FIXED; do echo "$_f"; done
        [ -f "$BASE/$1.state" ] && awk '{ print $1 }' "$BASE/$1.state"
    } | sort -u
}

# state_get <package> <name>: "size mtime md5 at id" of the last pass ("MISSING - - at -"), nothing if not seen
state_get() { awk -v n="$2" '$1 == n { print $2, $3, $4, $5, $6; exit }' "$BASE/$1.state" 2>/dev/null; }

# scan <package>: one pass. State file lines: <name> <size> <mtime> <md5> <date +%s when the md5 was taken> <id>. The
# state file is replaced only when something changed: a pass every TICK seconds must not write to /data each time.
scan() {
    pkg=$1
    st=$BASE/$pkg.state
    if ! installed "$pkg"; then
        if [ -f "$st" ]; then rm -f "$st"; say "$pkg: not installed any more"; fi
        return 0
    fi
    mkdir -p "$BASE" || return 0
    first=
    [ -f "$st" ] || first=1
    changed=$first
    now=$(date +%s)
    new=
    for n in $(names_of "$pkg"); do
        f=$MEDIA/$pkg/files/$n
        old=$(state_get "$pkg" "$n")
        cur=$(stat_of "$f")
        set -f; set -- $old; set +f
        os=$1; om=$2; o5=$3; oid=$5
        if [ -z "$cur" ]; then
            if [ "$os" = MISSING ]; then keep "$n $old"; continue; fi
            changed=1
            keep "$n MISSING - - $now -"
            if [ -z "$old" ]; then
                say "$pkg: baseline $n MISSING"
            else
                say "$pkg: changed $n MISSING (was size=$os mtime=$om md5=$o5)"
            fi
            continue
        fi
        if [ -n "$old" ] && [ "$os $om $oid" = "$cur" ]; then keep "$n $old"; continue; fi
        changed=1
        sum=$(md5_of "$f")
        set -f; set -- $cur; set +f
        keep "$n $1 $2 $sum $now $3"
        if [ -n "$first" ]; then
            say "$pkg: baseline $n size=$1 mtime=$2 md5=$sum"
        elif [ -z "$old" ] || [ "$os" = MISSING ]; then
            say "$pkg: changed $n size=$1 mtime=$2 md5=$sum (was MISSING)"
        elif [ "$os $om" = "$1 $2" ]; then
            say "$pkg: changed $n size=$1 mtime=$2 md5=$sum (was md5=$o5; rewritten with the same size and mtime: id $oid -> $3)"
        else
            say "$pkg: changed $n size=$1 mtime=$2 md5=$sum (was size=$os mtime=$om md5=$o5)"
        fi
    done
    [ -n "$changed" ] || return 0
    printf '%s' "$new" > "$st.new" && mv -f "$st.new" "$st"
}

# keep <state line>: one line of the state that scan writes when the pass changed something
keep() {
    new="$new$*
"
}

pass() { for _q in $LIST; do scan "$_q"; done; }

# scene <package> <what set it off>
scene() {
    pkg=$1
    why=$2
    mkdir -p "$BASE"
    t=$(uptime_s)
    # the rate limit holds within one boot only: BASE outlives a reboot, and an automated start reaches the game's
    # error at about the same uptime each boot
    boot=$(cat "$R/proc/sys/kernel/random/boot_id" 2>/dev/null)
    boot=${boot:--}
    set -f; set -- $(cat "$BASE/.$pkg.scene" 2>/dev/null); set +f
    if [ "$1" = "$boot" ] && [ -n "$2" ] && [ -n "$t" ] && [ "$t" -ge "$2" ] && [ $((t - $2)) -lt $GAP ]; then
        say "$pkg: resource error again within $GAP s of the last scene, not recorded"
        return 0
    fi
    echo "$boot $t" > "$BASE/.$pkg.scene"
    date '+%m-%d %H:%M:%S' > "$BASE/.$pkg.scenetime"
    t0=$(uptime_cs)
    gp=$(main_pid "$pkg")
    say "$pkg Init failed scene begin gamepid=${gp:-none} trigger: $why"
    # media always (its folder gone is part of the scene); the other views only where they can be seen at all
    views="media=$MEDIA/$pkg/files"
    for _v in "fuse=$FUSE/$pkg/files" ${gp:+"game=$R/proc/$gp/root/storage/emulated/0/Android/data/$pkg/files"}; do
        if [ -d "${_v#*=}" ]; then views="$views $_v"; else say "$pkg scene: no ${_v%%=*} view, ${_v#*="$R"} not there"; fi
    done
    bad=
    skip=
    msums=
    # the small manifests first, the indexes (tens of MB, three times over) last: the game may rewrite or drop its
    # manifests right after the error
    all=$(names_of "$pkg")
    names=$(printf '%s\n' "$all" | grep -v '\.idx$'; printf '%s\n' "$all" | grep '\.idx$')
    # every stat first, before any md5 (st_<file>_<view>)
    k=0
    for n in $names; do
        j=0
        for _v in $views; do
            _s=$(stat_of "${_v#*=}/$n")
            eval "st_${k}_$j=\$_s"
            j=$((j + 1))
        done
        k=$((k + 1))
    done
    k=0
    for n in $names; do
        old=$(state_get "$pkg" "$n")
        set -f; set -- $old; set +f
        os=$1; om=$2; o5=$3; oat=$4; oid=$5
        sums=
        j=0
        for _v in $views; do
            vn=${_v%%=*}
            f=${_v#*=}/$n
            eval "_s=\$st_${k}_$j"
            j=$((j + 1))
            note=
            if [ -z "$_s" ] && [ ! -e "$f" ]; then
                sum=MISSING; cs=MISSING; cm=-; cid=-
            else
                sum=$(md5_of "$f")
                set -f; set -- ${_s:-? ? ?}; set +f
                cs=$1; cm=$2; cid=$3
                _a=$(stat_of "$f")
                [ "$_a" = "$_s" ] || note=" (changed while being read, now: ${_a:-gone})"
            fi
            case "$sum" in
            unreadable*)
                # a read error is what this is after; only a view that root may not read is left out
                if [ "$vn" != media ] && case "$sum" in *Permission*) true ;; *) false ;; esac; then
                    cmp="unreadable, not compared (no permission)"
                    skip="$skip $vn:$n"
                else
                    bad=1
                    cmp="UNREADABLE (last pass md5=${o5:-none})"
                fi
                ;;
            *)
                if [ -z "$old" ]; then
                    cmp="not seen by a pass"
                elif [ "$sum" = "$o5" ] || { [ "$os" = MISSING ] && [ "$sum" = MISSING ]; }; then
                    cmp=same
                else
                    bad=1
                    cmp=DIFFERENT
                    if [ "$cs $cm" = "$os $om" ]; then
                        # inode and ctime are those of /data/media; the FUSE view need not show the same ones
                        if [ "$vn" != media ]; then
                            cmp="DIFFERENT with the same size and mtime"
                        elif [ "$cid" = "$oid" ]; then
                            cmp="DIFFERENT with the same size, mtime, inode and ctime"
                        else
                            cmp="DIFFERENT with the same size and mtime, but rewritten since (id $oid -> $cid)"
                        fi
                    fi
                    cmp="$cmp (last pass size=$os mtime=$om md5=$o5 at $oat)"
                fi
                sums="$sums $vn=$sum"
                ;;
            esac
            say "$pkg scene $vn $n size=$cs mtime=$cm md5=$sum$note, last pass: $cmp"
            [ "$vn" = media ] && msums="$msums $n=$sum"
        done
        k=$((k + 1))
        set -f; set -- $sums; set +f
        one=${1#*=}
        differ=
        for _x in "$@"; do [ "${_x#*=}" = "$one" ] || differ=1; done
        if [ -n "$differ" ]; then bad=1; say "$pkg scene $n views DIFFER:$sums"; fi
    done
    if [ -z "$bad" ]; then
        say "$pkg scene: same in every view and as at the last pass, page cache not dropped${skip:+; not readable for want of permission:$skip}"
    elif { echo 1 > "$R/proc/sys/vm/drop_caches"; } 2>/dev/null; then
        say "$pkg scene: dropped the page cache, md5 from /data/media again:"
        for n in $names; do
            f=$MEDIA/$pkg/files/$n
            before=?
            for _x in $msums; do case "$_x" in "$n="*) before=${_x#*=} ;; esac; done
            if [ -e "$f" ]; then sum=$(md5_of "$f"); else sum=MISSING; fi
            say "$pkg scene after drop_caches $n md5=$sum (before $before)"
        done
    else
        say "$pkg scene: cannot drop the page cache"
    fi
    say "$pkg scene meminfo: $(grep -E '^(MemTotal|MemFree|MemAvailable|Cached|SwapFree):' "$R/proc/meminfo" 2>/dev/null |
        tr -s ' ' | tr '\n' ' ')"
    [ -r "$R/proc/pressure/memory" ] && say "$pkg scene pressure/memory: $(tr '\n' ' ' < "$R/proc/pressure/memory")"
    kl=$(dmesg 2>/dev/null | tail -n 40)
    [ -n "$kl" ] || kl=$(logcat -b kernel -d -t 40 2>/dev/null)
    printf '%s\n' "$kl" | while IFS= read -r _l; do [ -n "$_l" ] && say "$pkg scene kernel: $_l"; done
    t1=$(uptime_cs)
    say "$pkg Init failed scene end (took $(( (t1 - t0) * 10 )) ms)"
}

# onlog <logcat line>: the scene of the package whose process logged it; when that process cannot be told any more,
# of every listed package that is installed. A process of another app saying the same is not ours.
onlog() {
    line=$1
    case "$line" in
    *"[ResourceManager] Init failed"* | *"Failed to deserialize manifest"*) ;;
    *) return 0 ;;
    esac
    mkdir -p "$BASE"
    [ "$(cat "$BASE/.lastline" 2>/dev/null)" = "$line" ] && return 0
    printf '%s\n' "$line" > "$BASE/.lastline"
    # threadtime: MM-DD hh:mm:ss.mmm PID TID level tag: message
    set -f; set -- $line; set +f
    lp=$3
    case "$lp" in '' | *[!0-9]*) lp= ;; esac
    c=
    [ -n "$lp" ] && c=$(cmd_of "$lp")
    if [ -n "$c" ]; then
        c=${c%%:*}
        for _q in $LIST; do [ "$_q" = "$c" ] && scene "$_q" "$line"; done
        return 0
    fi
    for _q in $LIST; do installed "$_q" && scene "$_q" "$line (process ${lp:-?} gone)"; done
}

readlog() {
    logcat $LOGCAT_ARGS 2>/dev/null | while IFS= read -r _l; do onlog "$_l"; done
}

watchers() { pgrep -f "$TAG.sh watch"; }
errwatchers() { pgrep -f "$TAG.sh errwatch"; }
readers() { pgrep -f "logcat $LOGCAT_ARGS"; }
# loops <pid>...: those whose parent is not among them. A $(...) of a loop and the pipeline of readlog are subshells
# with the loop's own command line (seen on a guest: errwatch and its pipeline, a watcher amid its baseline pass);
# status names the loops only, so that one loop does not read as two.
loops() {
    _l=" $* "
    for _p in "$@"; do
        _pp=$(sed 's/.*) [^ ]* //; s/ .*//' "$R/proc/$_p/stat" 2>/dev/null)
        case "$_l" in *" ${_pp:--} "*) ;; *) echo "$_p" ;; esac
    done
}

case "$1" in
daemon)
    mkdir -p "$BASE"
    if [ -z "$(watchers)" ]; then
        # started anew (a boot, or after off): its first pass is the baseline
        rm -f "$BASE"/*.state "$BASE"/*.state.new
        nohup setsid sh "$0" watch > /dev/null 2>&1 &
    fi
    if [ -z "$(errwatchers)" ]; then
        # a logcat left behind by a reader that was stopped alone
        for p in $(readers); do kill "$p" 2>/dev/null; done
        nohup setsid sh "$0" errwatch > /dev/null 2>&1 &
    fi
    i=0
    while [ $i -lt 10 ] && { [ -z "$(watchers)" ] || [ -z "$(errwatchers)" ]; }; do sleep 0.1; i=$((i + 1)); done
    ;;
watch)
    for p in $(watchers); do
        [ "$p" -lt $$ ] && exit 0
    done
    while true; do
        pass
        sleep $TICK
    done
    ;;
errwatch)
    for p in $(errwatchers); do
        [ "$p" -lt $$ ] && exit 0
    done
    # no logcat while none of the games is installed: most users never have one, and a reader costs logd a copy of
    # every line of the main buffer. Installed later, the reader starts within TICK seconds.
    while true; do
        anyinstalled && readlog
        sleep $TICK
    done
    ;;
once)
    pass
    ;;
readlog)
    readlog
    ;;
onlog)
    onlog "$2"
    ;;
onerror)
    case " $LIST " in *" $2 "*) ;; *) echo "usage: $0 onerror <package of: $LIST>"; exit 2 ;; esac
    scene "$2" "by hand"
    ;;
off)
    # the loops first, so that none starts a new logcat, then the logcat readers (a reader's logcat outlives it)
    for p in $(watchers) $(errwatchers); do [ "$p" != "$$" ] && kill "$p" 2>/dev/null; done
    for p in $(readers); do kill "$p" 2>/dev/null; done
    say "stopped"
    ;;
status)
    echo "watchers: $(loops $(watchers) | tr '\n' ' ')"
    echo "errwatch: $(loops $(errwatchers) | tr '\n' ' ')"
    for p in $LIST; do
        if ! installed "$p"; then echo "$p: not installed"; continue; fi
        st=$BASE/$p.state
        if [ ! -f "$st" ]; then echo "$p: not scanned yet"; continue; fi
        s="watching $(grep -c . "$st") files, $(grep -c ' MISSING ' "$st") missing"
        [ -f "$BASE/.$p.scenetime" ] && s="$s; last scene at $(cat "$BASE/.$p.scenetime")"
        echo "$p: $s"
    done
    ;;
*)
    echo "usage: $0 daemon|watch|errwatch|once|readlog|onlog <line>|onerror <package>|off|status"
    exit 2
    ;;
esac
