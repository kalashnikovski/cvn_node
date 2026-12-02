#!/usr/bin/env bash
# mmpOS runs this to learn how the miner is doing:
#
#   mmp-stats.sh DEVICE_COUNT LOG_FILE
#
# It prints one JSON object in the form mmpOS's FAQ gives for a custom miner.
# The figures come from the miner itself, which answers on this machine at
# the port mmp-launch.sh started it with. Neither argument is needed. A miner
# that does not answer is reported with a speed of nought.

# Its own folder is found from the script's own name and nothing is left
# changed, so that it works whether mmpOS runs it or includes it.
stats_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=deploy/rigs/mmpos/mmp-external.conf
. "$stats_dir/mmp-external.conf"

api_port=60170
[[ -r $stats_dir/api-port ]] && read -r api_port < "$stats_dir/api-port"
[[ $api_port =~ ^[0-9]+$ ]] || api_port=60170

raw=$(curl --connect-timeout 2 --max-time 5 --silent --noproxy '*' "http://127.0.0.1:${api_port}/2/summary")
if [[ -z $raw ]] || ! jq -e '.hashrate' > /dev/null 2>&1 <<< "$raw"; then
	raw='{}'
fi

# One device, the processor. "air" is accepted, invalid, rejected, in that
# order. The speed is the miner's figure for the last ten seconds, in hashes
# a second; the miner gives none for its first moments.
jq -c --arg name "$EXTERNAL_NAME" --arg version "$EXTERNAL_VERSION" '
	(.results.shares_good // 0) as $good
	| ((.results.shares_total // 0) - $good) as $bad
	| {
		index: [0],
		busid: ["cpu"],
		hash: [(.hashrate.total[0] // 0)],
		units: "hs",
		air: [$good, 0, $bad],
		shares: {accepted: [$good], rejected: [$bad], invalid: [0]},
		miner_name: $name,
		miner_version: $version
	}' <<< "$raw"
