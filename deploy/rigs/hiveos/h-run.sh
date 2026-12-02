#!/usr/bin/env bash
# HiveOS runs this to start the miner. The options come from the file that
# h-config.sh wrote, one to a line.

cd "$(dirname "$0")" || exit 1
# shellcheck source=deploy/rigs/hiveos/h-manifest.conf
. ./h-manifest.conf

if [[ ! -s $CUSTOM_CONFIG_FILENAME ]]; then
	echo "xmrig_cvn: no options were written. Check the flight sheet's pool URL and wallet."
	exit 1
fi

mapfile -t xc_options < "$CUSTOM_CONFIG_FILENAME"

mkdir -p "$(dirname "$CUSTOM_LOG_BASENAME")"

# HiveOS stops a miner by sending Ctrl+C to everything in its window. "tee"
# is told to ignore that, so that it is still there to write the miner's last
# lines to the log. And the script ends with the miner's own result, not
# tee's, so that a miner that fell over is not reported as having ended well.
./xmrig "${xc_options[@]}" 2>&1 | tee --append --ignore-interrupts "$CUSTOM_LOG_BASENAME.log"
exit "${PIPESTATUS[0]}"
