#!/system/bin/sh
# modavd-prefetch.sh - launch prefetch (ModAVD/ModAVD#509): after a boot, the file ranges the game played last read at
# its last start are read into the page cache in the background, so that its first start of the boot reads less from
# the disk. Read-only for everything but its own folder DIR. Run as root (adb shell su 0 sh ...).
#
#   daemon                 once per boot: replay the manifest of the game played last (in the background); then start
#                          the watcher unless it runs already. Returns at once
#   watch                  loop: every TICK s, the apps in the foreground (top-app); an app installed in /data/app
#                          whose main process has been running RECORD_AFTER s and that has no manifest gets one,
#                          once per boot. Each foreground app's last-seen time is kept (which game was played last)
#   tick                   one look of the watcher (tests, by hand)
#   off                    stop the watcher and a replay or record in flight; the manifests stay
#   status                 the watcher, this boot's replay and the manifests, for the manager's log
#   record <pkg> [opts]    record now (the tool's record options)
#   replay <pkg> [opts]    replay now, in the foreground (the tool's replay options)
#   replay-bg <pkg> [opts] the same in the background; prints "started <pid>"
#   replay-all [opts]      every manifest, one after the other
#   show <pkg>             the manifest's summary
#   drop-caches            sync; echo 3 > /proc/sys/vm/drop_caches (a cold cache for a test)
#   clear <pkg>            remove the package's manifest and logs;   clear-all: the whole of DIR
#
# Why (ModAVD/ModAVD#509): the first start of a game after a cold boot took about 3.7 s longer than a second start in
# the same boot (Arknights, 12-11), about 2.2 s of it before the title page, and read 200-300 MB more.
#
# The tool (modavd-prefetch, ModAVD's prefetch/; the manager pushes it from the package) records with mincore() which
# pages of the game's files (APK, lib, oat, /data/data, Android/data and obb, what the game maps or has open) are in
# the page cache, up to 400 MB, and replays them by reading those ranges, at nice 10; a file whose size or mtime
# changed since (the game updated) is skipped. Replay never writes anything.
#
# What is recorded is what a start of the game left in the cache: the watcher records only while there is no manifest,
# that is, in a boot without a replay for that game, 2 minutes after its main process started (past the home page of
# the games measured). A replay that finds more than half of the files changed removes the manifest; the next run of
# the game records a new one. A manifest of less than MIN_MB is kept (so the app is not recorded again) but never
# replayed. Only the game played last is replayed: several manifests would take several times the memory. On a guest
# with less than 3.5 GB the replay reads at most 200 MB; whether its manifest is out of date is then judged by a dry
# run over all of it, not by the part read. "Played last" is the app that came to the foreground last.
#
# Every line the tool prints also goes to logcat (tag modavd-prefetch), which the problem report carries.

R=${MODAVD_PREFETCH_ROOT:-}
TAG=modavd-prefetch
BIN=${MODAVD_PREFETCH_BIN:-$R/data/local/tmp/modavd-prefetch}
DIR=${MODAVD_PREFETCH_DIR:-$R/data/local/modavd-prefetch}
TICK=${MODAVD_PREFETCH_TICK:-10}
RECORD_AFTER=${MODAVD_PREFETCH_RECORD_AFTER:-120}
MIN_MB=${MODAVD_PREFETCH_MIN_MB:-32}
# MemTotal (kB) under which the replay is cut to SMALL_MB
SMALL_KB=3670016
SMALL_MB=200

say() {
    echo "$TAG: $*"
    /system/bin/log -t $TAG "$*" 2>/dev/null
}

# run_logged <logfile> <args...>: the tool's output into the log file and logcat, its status back. NICE, when set,
# goes in front of the tool (nice -n 10)
NICE=
run_logged() {
    _lf=$1
    shift
    $NICE "$BIN" "$@" > "$_lf" 2>&1 < /dev/null
    _rc=$?
    while IFS= read -r _l; do say "$_l"; done < "$_lf"
    return $_rc
}

need_pkg() {
    case "$1" in
    */* | .* | *..*) ;;
    *.*) return 0 ;;
    esac
    echo "$TAG: package name needed" >&2
    exit 2
}

cmd_of() { { tr '\0' '\n' < "$R/proc/$1/cmdline"; } 2>/dev/null | head -n 1; }
uptime_s() { _u=$(cut -d' ' -f1 "$R/proc/uptime" 2>/dev/null); echo "${_u%.*}"; }
boot_id() { _b=$(cat "$R/proc/sys/kernel/random/boot_id" 2>/dev/null); echo "${_b:--}"; }

# age_of <pid>: seconds since the process started (empty if it cannot be told)
age_of() {
    _st=$(sed 's/.*) //' "$R/proc/$1/stat" 2>/dev/null | cut -d' ' -f20)
    case "$_st" in '' | *[!0-9]*) return 0 ;; esac
    _hz=$(getconf CLK_TCK 2>/dev/null)
    case "$_hz" in '' | *[!0-9]* | 0) _hz=100 ;; esac
    _up=$(uptime_s)
    case "$_up" in '' | *[!0-9]*) return 0 ;; esac
    echo $((_up - _st / _hz))
}

# installed_app <pkg>: installed in /data/app (not part of the system image)
installed_app() {
    for _d in "$R"/data/app/*/"$1"-* "$R"/data/app/"$1"-*; do
        [ -d "$_d" ] && return 0
    done
    return 1
}

# foreground: "<pid> <package>" of each main process of an app in the top-app cpuset
foreground() {
    _f=$R/dev/cpuset/top-app/cgroup.procs
    [ -r "$_f" ] || _f=$R/dev/cpuset/top-app/tasks
    for _p in $(cat "$_f" 2>/dev/null); do
        _c=$(cmd_of "$_p")
        case "$_c" in '' | *:* | */*) continue ;; *.*) ;; *) continue ;; esac
        installed_app "$_c" && echo "$_p $_c"
    done
}

# newboot: the per-boot markers (.b.*) are reset when the boot id changed since they were written
newboot() {
    # only when missing: a chmod every tick would write the folder's ctime every TICK seconds
    [ -d "$DIR" ] || { mkdir -p "$DIR" && chmod 700 "$DIR"; } || return 1
    _b=$(boot_id)
    [ "$(cat "$DIR/.boot" 2>/dev/null)" = "$_b" ] && return 0
    rm -rf "$DIR"/.b.*
    echo "$_b" > "$DIR/.boot"
}

# manifest_mb <manifest>: the total of its END line in whole MB, 0 if it has none (awk: the shell's arithmetic is 32-bit)
manifest_mb() {
    tail -n 1 "$1" 2>/dev/null | awk '$1 == "END" && $4 ~ /^[0-9]+$/ { printf "%d\n", $4 / 1048576; n = 1 } END { if (!n) print 0 }'
}

# last_played: the package whose manifest (of at least MIN_MB) belongs to the app seen in the foreground last; one
# never seen counts from the time it was recorded
last_played() {
    _best=
    _bt=-1
    for _m in "$DIR"/*.pf; do
        [ -f "$_m" ] || continue
        _q=${_m##*/}
        _q=${_q%.pf}
        [ "$(manifest_mb "$_m")" -ge "$MIN_MB" ] || continue
        _t=$(cat "$DIR/$_q.seen" 2>/dev/null)
        [ -n "$_t" ] || _t=$(awk '$1 == "recorded" { print $2; exit }' "$_m" 2>/dev/null)
        case "$_t" in '' | *[!0-9]*) _t=0 ;; esac
        if [ "$_t" -gt "$_bt" ]; then _best=$_q; _bt=$_t; fi
    done
    echo "$_best"
}

# boot_replay <pkg>: this boot's replay; a manifest whose files mostly changed is removed. --method read: pread
# every range into a buffer. readahead() / posix_fadvise() are hints only: measured on an instance (12-11) the former
# default auto left 49 % of the ranges in the cache, read 100 % (the tool's default since, given here all the same)
# summary_of <log>: the tool's last summary line,
# "replay: <pkg> : <done> of <n> files, ... skipped: gone <g> size <s> mtime <m>, ..."
summary_of() { grep '^replay: .* files, .*skipped: ' "$1" 2>/dev/null | tail -n 1; }

boot_replay() {
    pkg=$1
    set -- --method read
    capped=
    mt=$(awk '/^MemTotal:/ { print $2; exit }' "$R/proc/meminfo" 2>/dev/null)
    case "$mt" in '' | *[!0-9]*) ;; *) [ "$mt" -lt $SMALL_KB ] && set -- "$@" --max-mb $SMALL_MB && capped=1 ;; esac
    echo "replaying $pkg" > "$DIR/.b.state"
    run_logged "$DIR/$pkg.replay.log" replay "$DIR/$pkg.pf" "$@"
    rc=$?
    sum=$(summary_of "$DIR/$pkg.replay.log")
    # whether the manifest is out of date is judged on all of it: a replay cut to SMALL_MB looked at the first files
    # only, so then a dry run (it only checks the files, reads nothing) looks at every one
    full=$sum
    if [ -n "$capped" ]; then
        run_logged "$DIR/$pkg.check.log" replay "$DIR/$pkg.pf" --dry-run
        full=$(summary_of "$DIR/$pkg.check.log")
    fi
    n=$(echo "$full" | sed -n 's/.* of \([0-9]*\) files,.*/\1/p')
    sk=$(echo "$full" | sed -n 's/.*skipped: gone \([0-9]*\) size \([0-9]*\) mtime \([0-9]*\),.*/\1 \2 \3/p')
    set -f; set -- $sk; set +f
    changed=$((${1:-0} + ${2:-0} + ${3:-0}))
    if [ -n "$n" ] && [ "$n" -gt 0 ] && [ $((changed * 2)) -gt "$n" ]; then
        rm -f "$DIR/$pkg.pf"
        say "$pkg: $changed of $n files changed since the recording (the game updated): manifest removed, recorded again at the next run"
        echo "stale $pkg ($changed of $n files changed)" > "$DIR/.b.state"
    elif [ $rc -eq 4 ] && [ -n "$sum" ]; then
        # the tool read part of the plan: deadline, signal, a read error or a file shorter than its ranges
        echo "partial $pkg: $(echo "$sum" | sed 's/^replay: [^:]*: //')" > "$DIR/.b.state"
    elif [ $rc -ne 0 ] || [ -z "$sum" ]; then
        echo "failed $pkg (exit $rc)" > "$DIR/.b.state"
    else
        echo "replayed $pkg: $(echo "$sum" | sed 's/^replay: [^:]*: //')" > "$DIR/.b.state"
    fi
}

# tick: one look at the foreground
tick() {
    newboot
    fg=$(foreground)
    # .b.fg: the apps in the foreground at the last look; written only when that changes (not every TICK)
    now=$(echo "$fg" | awk 'NF == 2 { print $2 }')
    was=$(cat "$DIR/.b.fg" 2>/dev/null)
    [ "$now" = "$was" ] || echo "$now" > "$DIR/.b.fg"
    echo "$fg" | while read -r pid pkg; do
        [ -n "$pkg" ] || continue
        # came to the foreground since the last look (also back, after another app): it is the app seen last
        echo "$was" | grep -qxF "$pkg" || date +%s > "$DIR/$pkg.seen"
        [ -f "$DIR/$pkg.pf" ] && continue
        [ -e "$DIR/.b.rec.$pkg" ] && continue
        age=$(age_of "$pid")
        [ -n "$age" ] && [ "$age" -ge "$RECORD_AFTER" ] || continue
        : > "$DIR/.b.rec.$pkg"
        say "$pkg: running for ${age} s without a manifest: recording"
        # nice: the game is running; the tool itself only lowers its priority for a replay
        NICE="nice -n 10"
        run_logged "$DIR/$pkg.record.log" record "$pkg" "$DIR/$pkg.pf"
        NICE=
    done
}

watchers() { pgrep -f "$TAG.sh watch"; }
replayers() { pgrep -f "$TAG.sh boot-replay"; }
tools() { pgrep -f "$BIN replay"; pgrep -f "$BIN record"; }

cmd=$1
[ $# -gt 0 ] && shift
case "$cmd" in
daemon)
    newboot || exit 1
    # mkdir is atomic: two starts adopting the same boot replay once
    if mkdir "$DIR/.b.replay" 2>/dev/null; then
        p=$(last_played)
        if [ -n "$p" ]; then
            echo "replaying $p" > "$DIR/.b.state"
            nohup setsid sh "$0" boot-replay "$p" > /dev/null 2>&1 &
        else
            echo "none (no manifest of at least $MIN_MB MB yet)" > "$DIR/.b.state"
        fi
    fi
    if [ -z "$(watchers)" ]; then
        nohup setsid sh "$0" watch > /dev/null 2>&1 &
    fi
    i=0
    while [ $i -lt 10 ] && [ -z "$(watchers)" ]; do sleep 0.1; i=$((i + 1)); done
    ;;
boot-replay)
    need_pkg "$1"
    boot_replay "$1"
    ;;
tick)
    # one look of the watcher (tests, by hand)
    tick
    ;;
watch)
    for p in $(watchers); do
        [ "$p" -lt $$ ] && exit 0
    done
    while true; do
        tick
        sleep "$TICK"
    done
    ;;
off)
    for p in $(watchers) $(replayers); do [ "$p" != "$$" ] && kill "$p" 2>/dev/null; done
    for p in $(tools); do kill "$p" 2>/dev/null; done
    say "stopped"
    ;;
status)
    echo "watchers: $(watchers | tr '\n' ' ')"
    if [ "$(cat "$DIR/.boot" 2>/dev/null)" = "$(boot_id)" ] && [ -f "$DIR/.b.state" ]; then
        echo "boot: $(cat "$DIR/.b.state")"
    else
        echo "boot: not started"
    fi
    now=$(date +%s)
    for m in "$DIR"/*.pf; do
        [ -f "$m" ] || continue
        q=${m##*/}
        q=${q%.pf}
        t=$(awk '$1 == "recorded" { print $2; exit }' "$m" 2>/dev/null)
        case "$t" in '' | *[!0-9]*) t=$now ;; esac
        echo "$q: $(manifest_mb "$m") MB, recorded $(((now - t) / 3600)) h ago"
    done
    ;;
record)
    need_pkg "$1"
    pkg=$1
    shift
    mkdir -p "$DIR" && chmod 700 "$DIR" || exit 1
    run_logged "$DIR/$pkg.record.log" record "$pkg" "$DIR/$pkg.pf" "$@"
    ;;
replay)
    need_pkg "$1"
    pkg=$1
    shift
    if [ ! -f "$DIR/$pkg.pf" ]; then
        say "no manifest for $pkg ($DIR/$pkg.pf), nothing to do"
        exit 0
    fi
    run_logged "$DIR/$pkg.replay.log" replay "$DIR/$pkg.pf" "$@"
    ;;
replay-bg)
    need_pkg "$1"
    (nohup sh "$0" replay "$@" > /dev/null 2>&1 & echo "started $!")
    ;;
replay-all)
    for m in "$DIR"/*.pf; do
        [ -f "$m" ] || continue
        q=${m##*/}
        q=${q%.pf}
        run_logged "$DIR/$q.replay.log" replay "$m" "$@"
    done
    ;;
show)
    need_pkg "$1"
    "$BIN" show "$DIR/$1.pf"
    ;;
drop-caches)
    sync
    echo 3 > "$R/proc/sys/vm/drop_caches" && say "page cache dropped"
    ;;
clear)
    need_pkg "$1"
    rm -f "$DIR/$1.pf" "$DIR/$1.record.log" "$DIR/$1.replay.log" "$DIR/$1.seen" "$DIR/.b.seen.$1" "$DIR/.b.rec.$1"
    ;;
clear-all)
    rm -rf "$DIR"
    ;;
*)
    echo "usage: $0 daemon|watch|tick|off|status|record <pkg>|replay <pkg>|replay-bg <pkg>|replay-all|show <pkg>|drop-caches|clear <pkg>|clear-all"
    exit 2
    ;;
esac
