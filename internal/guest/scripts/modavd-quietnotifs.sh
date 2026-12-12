#!/system/bin/sh
# modavd-quietnotifs.sh [data] - the system's own data warning and data limit
# off; apps' notifications stay. Run as root (adb shell su 0 sh ... [parts]).
# modavd runs "data" once per instance (ModAVD/ModAVD#359); with no argument it
# runs too.
#
# Why: bulk traffic goes over eth0 (mas-wifi-fastpath.sh), which Android counts
# as mobile data. A game download soon passes the default warning (2 GiB), and
# the system posts "Data warning: You've used ... of data" (pkg android, channel
# NETWORK_ALERTS) again every billing cycle; a data limit, were there one, would
# cut mobile data and send the traffic over the slow Wi-Fi.
#
# What it does (measured 12-01 on 0.44.1, it survives a reboot):
#
# data - carrier config, persistent override (-p): data warning and data limit
#     -2 (DATA_CYCLE_THRESHOLD_DISABLED; -1 would be the system default) and
#     the rapid usage alert off. NetworkPolicyManager then sets the inferred
#     policy to warningBytes=-1 limitBytes=-1 at once and withdraws a data
#     warning it had posted by itself. A policy the user set in Settings
#     (inferred=false) is not touched by the system. The network stays as it
#     is (eth0 up, MOBILE and WIFI validated, nothing restricted).
#     set-value's "New value" is sometimes the old one: get-value is the check.
#     Measured 12-02 (headless, 0.44.1): while the default subscription does not
#     exist yet (from the phone service answering until the SIM state is
#     LOADED, 1-3 s of every boot) get-value reads the stock values and a
#     set-value is dropped without a word - not stored either, it does not show
#     up after the SIM is loaded. After LOADED a set-value is read back at once
#     for the first key, up to a second later for the next ones. So the set and
#     the read-back are one round that repeats (a second apart, up to
#     MODAVD_QUIET_CC_WAIT seconds), and a round counts only when the SIM was
#     LOADED before its first set-value (gsm.sim.state is read once, at the
#     start of the round). A system whose SIM never gets LOADED (none, or one
#     that stays ABSENT) would fail for ever that way: when the wait is used up,
#     a last round that read back right counts, and the output says the SIM
#     state and that the read-back decided - but only when the SIM is not about
#     to change: if any comma-separated part of gsm.sim.state is READY or
#     NOT_READY, or it is empty, the SIM may still come up (and the overrides
#     set before it did are lost), so that is a failure ("cc failed: sim=...
#     (want LOADED)") and the next boot tries again.
#
# Prints one line per item, "part data: ok" / "part data: failed" for every part
# it ran, and last "result: ok" (every part ran as asked; exit 0) or
# "result: failed" (exit 1).
#
# MODAVD_QUIET_CC_WAIT (seconds, default 12): how long the carrier config may
# take to accept the overrides after the boot.
# MODAVD_QUIET_WAIT (seconds, default 10): how long the policy may take to follow.
# Anything but a number of up to four digits is the default.

parts="$*"
[ -n "$parts" ] || parts="data"
want() {
	case " $parts " in
	*" $1 "*) return 0 ;;
	esac
	return 1
}

# number_or VALUE DEFAULT: VALUE when it is a non-negative whole number of up to four digits
number_or() {
	case $1 in
	'' | *[!0-9]* | ?????*) echo "$2" ;;
	*) echo "$1" ;;
	esac
}
CC_WAIT=$(number_or "$MODAVD_QUIET_CC_WAIT" 12)
WAIT=$(number_or "$MODAVD_QUIET_WAIT" 10)
fail=0

cc_value() {
	cmd phone cc get-value "$1" 2>/dev/null | tr -d '\r' | awk -v k="$1" '$1 == k { v = $NF } END { print v }'
}

# sim_changing STATE: the SIM may still change - a comma-separated part of gsm.sim.state is READY or NOT_READY
# (whole parts: NOT_READY has READY in it), or there is no state yet
sim_changing() {
	[ -n "$1" ] || return 0
	oldifs=$IFS
	IFS=,
	for part in $1; do
		case $part in
		READY | NOT_READY)
			IFS=$oldifs
			return 0
			;;
		esac
	done
	IFS=$oldifs
	return 1
}

# One round: the SIM state first (read once, kept in cc_sim), then every key set and read back. cc_lines holds the
# round's lines per key, cc_read_ok = 1 when all three read back as set, cc_sim_ok = 1 when the SIM was loaded
# before the first set.
cc_round() {
	cc_lines=
	cc_read_ok=1
	cc_sim_ok=1
	cc_sim=$(getprop gsm.sim.state 2>/dev/null | tr -d '\r')
	case $cc_sim in
	*LOADED*) ;;
	*) cc_sim_ok=0 ;;
	esac
	for kv in data_warning_threshold_bytes_long=-2 data_limit_threshold_bytes_long=-2 data_rapid_notification_bool=false; do
		k=${kv%%=*}
		v=${kv#*=}
		cmd phone cc set-value -p "$k" "$v" >/dev/null 2>&1
		got=$(cc_value "$k")
		if [ "$got" = "$v" ]; then
			cc_lines="${cc_lines}cc: $k=$got
"
		else
			cc_lines="${cc_lines}cc failed: $k=${got:-?} (want $v)
"
			cc_read_ok=0
		fi
	done
}

# inferred policies that still warn or limit (the user's own ones are theirs)
pending() {
	dumpsys netpolicy 2>/dev/null | tr -d '\r' | grep 'NetworkPolicy{' | grep 'inferred=true' |
		grep -v 'warningBytes=-1 limitBytes=-1'
}

if want data; then
	data_ok=1
	rounds=0
	cc_start=$(date +%s 2>/dev/null)
	while :; do
		rounds=$((rounds + 1))
		cc_round
		[ $cc_read_ok = 1 ] && [ $cc_sim_ok = 1 ] && break
		# the clock bounds the wait; the round count only guards against a date that prints nothing
		cc_now=$(date +%s 2>/dev/null)
		[ $((${cc_now:-0} - ${cc_start:-0})) -ge "$CC_WAIT" ] && break
		[ $rounds -gt "$CC_WAIT" ] && break
		sleep 1
	done
	cc_now=$(date +%s 2>/dev/null)
	cc_secs=$((${cc_now:-0} - ${cc_start:-0}))
	if [ $cc_read_ok = 1 ] && [ $cc_sim_ok = 1 ]; then
		printf '%s' "$cc_lines"
		echo "cc wait: rounds=$rounds seconds=$cc_secs"
	elif [ $cc_read_ok = 1 ] && ! sim_changing "$cc_sim"; then
		printf '%s' "$cc_lines"
		echo "cc wait: rounds=$rounds seconds=$cc_secs sim=$cc_sim"
		echo "cc: sim=$cc_sim (not LOADED within $CC_WAIT s), judged by the read-back"
	else
		[ $cc_sim_ok = 1 ] || echo "cc failed: sim=${cc_sim:-?} (want LOADED)"
		printf '%s' "$cc_lines"
		data_ok=0
	fi

	if [ $data_ok = 1 ]; then
		n=0
		left=$(pending)
		while [ -n "$left" ] && [ $n -lt "$WAIT" ]; do
			sleep 1
			n=$((n + 1))
			left=$(pending)
		done
		if [ -n "$left" ]; then
			echo "policy failed: $(echo "$left" | sed -n 's/.*\(warningBytes=[^ ]* limitBytes=[^ ]*\).*/\1/p' | head -1)"
			data_ok=0
		else
			echo "policy: no data warning or limit"
		fi
	fi
	if [ $data_ok = 1 ]; then
		echo "part data: ok"
	else
		echo "part data: failed"
		fail=1
	fi
fi

if [ $fail = 0 ]; then
	echo "result: ok"
else
	echo "result: failed"
fi
exit $fail
