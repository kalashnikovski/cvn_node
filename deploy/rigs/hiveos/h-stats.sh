#!/usr/bin/env bash
# The HiveOS agent includes this script to learn how the miner is doing. It
# must set two variables: khs, the miner's speed in thousands of hashes a
# second, and stats, a JSON object.
#
# The figures come from the miner itself, which answers on this machine at
# the port h-manifest.conf names. A miner that does not answer is reported as
# khs=0 and stats=null, which is what HiveOS expects of a miner that is not
# running.
#
# The script is included, not run, so its own variables all begin with xc_.

# khs and stats are read by the agent that includes this script.
# shellcheck disable=SC2034

xc_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=deploy/rigs/hiveos/h-manifest.conf
. "$xc_dir/h-manifest.conf"

khs=0
stats=null

xc_raw=$(curl --connect-timeout 2 --max-time 5 --silent --noproxy '*' "http://127.0.0.1:${XMRIG_CVN_API_PORT}/2/summary")

if [[ -n $xc_raw ]] && jq -e '.hashrate' > /dev/null 2>&1 <<< "$xc_raw"; then
	# The processor's temperature, from HiveOS's own tool where it has one.
	xc_temp=$(cpu-temp 2> /dev/null)
	[[ $xc_temp =~ ^[0-9]+([.][0-9]+)?$ ]] || xc_temp=null

	# The speed over the last ten seconds. The miner gives none for its first
	# moments, and that is reported as nought.
	khs=$(jq -r '(.hashrate.total[0] // 0) / 1000' <<< "$xc_raw")

	stats=$(jq -c --argjson temp "$xc_temp" --arg algo "${CUSTOM_ALGO:-}" '
		(.results.shares_good // 0) as $good
		| {
			hs: [(.hashrate.total[0] // 0)],
			hs_units: "hs",
			temp: [$temp],
			fan: [null],
			uptime: (.uptime // 0),
			ver: ((.version // "unknown") + "-cvn"),
			ar: [$good, ((.results.shares_total // 0) - $good)],
			bus_numbers: [null]
		}
		+ (if $algo == "" then {} else {algo: $algo} end)' <<< "$xc_raw")
fi

[[ -z $khs ]] && khs=0
[[ -z $stats ]] && stats=null
