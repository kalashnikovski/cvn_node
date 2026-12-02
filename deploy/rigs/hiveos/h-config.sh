#!/usr/bin/env bash
# HiveOS calls this each time the miner is started, with the flight sheet's
# values already set: CUSTOM_URL (the pool), CUSTOM_TEMPLATE (the wallet, with
# the worker's name if the template has one), CUSTOM_PASS and
# CUSTOM_USER_CONFIG (the "Extra config arguments").
#
# It writes the options the miner is started with, one to a line, into the
# file that h-manifest.conf names. h-run.sh reads them back.
#
# HiveOS includes this script in one of its own, so it ends with "return"
# where a script run by itself would say "exit", and it sets no shell option
# that would stay set afterwards.

xc_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=deploy/rigs/hiveos/h-manifest.conf
. "$xc_dir/h-manifest.conf"

xc_conf=$CUSTOM_CONFIG_FILENAME
mkdir -p "$(dirname "$xc_conf")"
: > "$xc_conf"

# A flight sheet may name several pools. The miner is given the first.
xc_url=$(printf '%s' "${CUSTOM_URL:-}" | awk 'NF { print $1; exit }')

# xc_refuse TEXT   says why the miner cannot be started: in the miner's
# window, and on the rig's page at HiveOS, where its owner will look first.
# "message" is HiveOS's own command, and is not there anywhere else.
xc_refuse() {
	echo "xmrig_cvn: $1"
	if command -v message > /dev/null 2>&1; then
		message error "xmrig_cvn: $1" > /dev/null 2>&1
	fi
}

if [[ -z $xc_url ]]; then
	xc_refuse "the flight sheet has no pool URL. Nothing to start."
	return 1 2>/dev/null || exit 1
fi
if [[ -z ${CUSTOM_TEMPLATE:-} ]]; then
	xc_refuse "the flight sheet has no wallet. The miner logs in with your CVN address."
	return 1 2>/dev/null || exit 1
fi

{
	printf '%s\n' \
		-o "$xc_url" \
		-u "$CUSTOM_TEMPLATE" \
		-p "${CUSTOM_PASS:-x}" \
		-a rx/0 \
		--donate-level 0 \
		--keepalive \
		--no-color \
		--print-time 60 \
		--retry-pause 5 \
		--http-host 127.0.0.1 \
		--http-port "$XMRIG_CVN_API_PORT"
	# "Extra config arguments" are options of XMRig, set apart by spaces, for
	# example: -t 8 --cpu-priority 2. They come last. They are not for the
	# pool, the wallet or the port above: a second -o adds a second pool and
	# does not replace the first, and another --http-port would leave
	# h-stats.sh asking at the wrong one. The brackets keep "set -f" from
	# staying set in HiveOS's script.
	(
		set -f
		# shellcheck disable=SC2086
		for xc_option in ${CUSTOM_USER_CONFIG:-}; do
			printf '%s\n' "$xc_option"
		done
	)
} > "$xc_conf"
