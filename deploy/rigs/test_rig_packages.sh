#!/usr/bin/env bash
# Tests the rig-system scripts with a stand-in for the miner, so that no rig
# is needed and nothing is mined.
#
#   bash deploy/rigs/test_rig_packages.sh
#
# It checks that each script gives the miner exactly the options it should,
# refuses a flight sheet or command line that cannot work, reports the
# miner's speed in the form each rig system asks for, and that the packages
# build to the same bytes twice.
#
# The tests of the two speed scripts need jq, curl and python3. Where one is
# missing they are skipped and the last line says so. With RIG_TESTS_ALL=1 a
# skipped test counts as a failure; the workflow on GitHub sets that.

set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
server_pid=""
cleanup() {
	[[ -n $server_pid ]] && kill "$server_pid" 2> /dev/null
	rm -r -f "$work"
}
trap cleanup EXIT

passed=0
failures=0
skipped=""

# same NAME GOT WANTED
same() {
	if [[ $2 == "$3" ]]; then
		passed=$((passed + 1))
		echo "ok    $1"
	else
		failures=$((failures + 1))
		echo "FAIL  $1"
		echo "      wanted: ${3//$'\n'/ | }"
		echo "      got:    ${2//$'\n'/ | }"
	fi
}

# stand_in FOLDER   puts a stand-in for the miner there. It writes down what
# it was started with and does nothing else.
stand_in() {
	cat > "$1/xmrig" << 'EOF'
#!/usr/bin/env bash
# A stand-in for the miner, XMRig-CVN, used by test_rig_packages.sh.
printf '%s\n' "$@" > "$(dirname "$0")/started-with"
echo "the stand-in for the miner was started"
EOF
	chmod +x "$1/xmrig"
}

# The options every start has, after the pool, the address and the password.
always=$'-a\nrx/0\n--donate-level\n0\n--keepalive\n--no-color\n--print-time\n60\n--retry-pause\n5\n--http-host\n127.0.0.1\n--http-port'

# --- HiveOS ------------------------------------------------------------------

# The package as it would sit on a rig, with the two folders HiveOS keeps
# miners and logs in moved into the test's own folder.
hive="$work/hive/xmrig_cvn"
mkdir -p "$hive"
cp "$here"/hiveos/h-* "$hive/"
sed -i -e "s|/hive/miners/custom|$work/hive|" -e "s|/var/log/miner|$work/log|" "$hive/h-manifest.conf"
stand_in "$hive"
conf="$hive/xmrig_cvn.conf"

(
	CUSTOM_URL="stratum+tcp://pool.example.org:18083"
	CUSTOM_TEMPLATE="CVN_example_address.rig1"
	CUSTOM_PASS=""
	# The star must reach the miner as a star, not as the names of files.
	CUSTOM_USER_CONFIG="-t 8 --cpu-priority 2 *"
	cd "$work" || exit 1
	# shellcheck source=deploy/rigs/hiveos/h-config.sh
	. "$hive/h-config.sh"
)
same "HiveOS: a flight sheet becomes the miner's options" "$(cat "$conf")" \
	$'-o\nstratum+tcp://pool.example.org:18083\n-u\nCVN_example_address.rig1\n-p\nx\n'"$always"$'\n60170\n-t\n8\n--cpu-priority\n2\n*'

bash "$hive/h-run.sh" > /dev/null
same "HiveOS: the miner is started with exactly those options" "$(cat "$hive/started-with" 2> /dev/null)" "$(cat "$conf")"
same "HiveOS: what the miner prints is kept in the log HiveOS reads" "$(cat "$work/log/xmrig_cvn/xmrig_cvn.log" 2> /dev/null)" "the stand-in for the miner was started"

(
	CUSTOM_URL=$'pool-a.example.org:18083\npool-b.example.org:18083'
	CUSTOM_TEMPLATE="CVN_example_address"
	CUSTOM_PASS="secret"
	CUSTOM_USER_CONFIG=""
	# shellcheck source=deploy/rigs/hiveos/h-config.sh
	. "$hive/h-config.sh"
)
same "HiveOS: of several pools the first is used, and a password is passed on" "$(cat "$conf")" \
	$'-o\npool-a.example.org:18083\n-u\nCVN_example_address\n-p\nsecret\n'"$always"$'\n60170'

left=$(
	CUSTOM_URL="pool.example.org:18083"
	CUSTOM_TEMPLATE="CVN_example_address"
	CUSTOM_PASS="x"
	CUSTOM_USER_CONFIG="-t 4"
	# shellcheck source=deploy/rigs/hiveos/h-config.sh
	. "$hive/h-config.sh"
	case $- in *f*) echo "changed" ;; *) echo "as it was" ;; esac
)
same "HiveOS: h-config.sh leaves the shell that includes it as it was" "$left" "as it was"

rm -f "$hive/started-with"
(
	CUSTOM_URL=""
	CUSTOM_TEMPLATE="CVN_example_address"
	# shellcheck source=deploy/rigs/hiveos/h-config.sh
	. "$hive/h-config.sh"
) > /dev/null
status=$?
same "HiveOS: a flight sheet with no pool is refused, and no options are left behind" "$status $(wc -c < "$conf" | tr -d ' ')" "1 0"
bash "$hive/h-run.sh" > /dev/null
status=$?
same "HiveOS: with no options written, the miner is not started" "$status $([[ -e $hive/started-with ]] && echo started || echo "not started")" "1 not started"

(
	CUSTOM_URL="pool.example.org:18083"
	CUSTOM_TEMPLATE=""
	# shellcheck source=deploy/rigs/hiveos/h-config.sh
	. "$hive/h-config.sh"
) > /dev/null
status=$?
same "HiveOS: a flight sheet with no wallet is refused" "$status $(wc -c < "$conf" | tr -d ' ')" "1 0"

# --- mmpOS -------------------------------------------------------------------

mmp="$work/mmp"
mkdir -p "$mmp"
cp "$here"/mmpos/mmp-* "$mmp/"
stand_in "$mmp"

bash "$mmp/mmp-launch.sh" --pool pool.example.org:18083 --user CVN_example_address --password secret --api-port 4444 -t 8 > /dev/null
same "mmpOS: a command line becomes the miner's options, with anything extra last" "$(cat "$mmp/started-with" 2> /dev/null)" \
	$'-o\npool.example.org:18083\n-u\nCVN_example_address\n-p\nsecret\n'"$always"$'\n4444\n-t\n8'
same "mmpOS: the port is written down for mmp-stats.sh" "$(cat "$mmp/api-port" 2> /dev/null)" "4444"

bash "$mmp/mmp-launch.sh" --pool pool.example.org:18083 --user CVN_example_address > /dev/null
same "mmpOS: the pool and the address are enough" "$(cat "$mmp/started-with" 2> /dev/null)" \
	$'-o\npool.example.org:18083\n-u\nCVN_example_address\n-p\nx\n'"$always"$'\n60170'

for port in "%api_port%" 0 80 70000 abc; do
	bash "$mmp/mmp-launch.sh" --pool pool.example.org:18083 --user CVN_example_address --password "%password%" --api-port "$port" > /dev/null
	same "mmpOS: the port '$port' is not usable, so the usual one is taken" "$(cat "$mmp/api-port" 2> /dev/null) $(sed -n 6p "$mmp/started-with")" "60170 x"
done

refused() {
	local name=$1
	shift
	rm -f "$mmp/started-with"
	bash "$mmp/mmp-launch.sh" "$@" > /dev/null
	local status=$?
	same "$name" "$status $([[ -e $mmp/started-with ]] && echo started || echo "not started")" "1 not started"
}
refused "mmpOS: a pool placeholder that was not filled in is refused" --pool "%pool_server%:%pool_port%" --user CVN_example_address
refused "mmpOS: an address placeholder that was not filled in is refused" --pool pool.example.org:18083 --user "%user%"
refused "mmpOS: a command line with no address is refused" --pool pool.example.org:18083
refused "mmpOS: a command line with no pool is refused" --user CVN_example_address
refused "mmpOS: an option with nothing after it is refused" --user CVN_example_address --pool

# --- Building the packages ---------------------------------------------------

# A stand-in for the miner's published archive, laid out as that one is.
mkdir -p "$work/standin/xmrig-cvn"
stand_in "$work/standin/xmrig-cvn"
echo "A stand-in for the miner's licence." > "$work/standin/xmrig-cvn/LICENSE"
tar --force-local -czf "$work/standin.tar.gz" -C "$work/standin" xmrig-cvn
standin_sum=$(sha256sum "$work/standin.tar.gz" | cut -d' ' -f1)

CVN_XMRIG_TARBALL="$work/standin.tar.gz" CVN_XMRIG_SHA256="$standin_sum" bash "$here/build_rig_packages.sh" "$work/first" > "$work/first.log" 2>&1
first=$?
CVN_XMRIG_TARBALL="$work/standin.tar.gz" CVN_XMRIG_SHA256="$standin_sum" bash "$here/build_rig_packages.sh" "$work/second" > "$work/second.log" 2>&1
second=$?
same "Building: both packages are built, and the script's own checks of them pass" "$first $second" "0 0"
[[ $first -ne 0 ]] && sed 's/^/      /' "$work/first.log"

alike="the same"
for package in xmrig_cvn-6.26.0_2r1.tar.gz xmrig_cvn-6.26.0_2r1_mmpos.tar.gz SHA256SUMS_RIG_PACKAGES; do
	cmp -s "$work/first/$package" "$work/second/$package" || alike="$package differs"
done
same "Building: a second build gives the same bytes" "$alike" "the same"
same "Building: a build from a stand-in says that it is one" "$(grep -c "stand-in for the miner" "$work/first.log")" "1"

CVN_XMRIG_TARBALL="$work/standin.tar.gz" CVN_XMRIG_SHA256="0000" bash "$here/build_rig_packages.sh" "$work/third" > /dev/null 2>&1
status=$?
same "Building: a miner whose sum is not the expected one is not packaged" "$status $(find "$work/third" -type f | wc -l | tr -d ' ')" "1 0"

# --- The speed scripts -------------------------------------------------------

missing=""
for tool in jq curl python3; do
	command -v "$tool" > /dev/null 2>&1 || missing="$missing $tool"
done

# hive_stats [SETTING...]   prints what the HiveOS agent would be left with:
# khs on one line and stats on the next.
hive_stats() {
	(
		for setting in "$@"; do
			eval "$setting"
		done
		# shellcheck source=deploy/rigs/hiveos/h-stats.sh
		. "$hive/h-stats.sh"
		printf '%s\n' "$khs"
		jq -S -c . <<< "$stats"
	)
}

none='{"air":[0,0,0],"busid":["cpu"],"hash":[0],"index":[0],"miner_name":"xmrig_cvn","miner_version":"6.26.0_2r1","shares":{"accepted":[0],"invalid":[0],"rejected":[0]},"units":"hs"}'

if [[ -n $missing ]]; then
	skipped="the speed scripts were not tested: this machine has no$missing"
else
	# The miner answers on a port of this machine. Here a small web server
	# answers in its place, with a reply written after the miner's own.
	web="$work/web"
	mkdir -p "$web/2"
	cp "$here/testdata/summary.json" "$web/2/summary"
	python3 -m http.server 60170 --bind 127.0.0.1 --directory "$web" > /dev/null 2>&1 &
	server_pid=$!
	for _ in $(seq 1 50); do
		curl --silent --max-time 1 --noproxy '*' http://127.0.0.1:60170/2/summary > /dev/null && break
		sleep 0.1
	done
	echo 60170 > "$mmp/api-port"

	same "mmpOS: the miner's speed and shares, as mmpOS asks for them" "$(bash "$mmp/mmp-stats.sh" 1 /dev/null | jq -S -c .)" \
		'{"air":[41,0,2],"busid":["cpu"],"hash":[17900],"index":[0],"miner_name":"xmrig_cvn","miner_version":"6.26.0_2r1","shares":{"accepted":[41],"invalid":[0],"rejected":[2]},"units":"hs"}'
	same "HiveOS: the miner's speed and shares, as HiveOS asks for them" "$(hive_stats 'cpu-temp() { echo 55; }')" \
		$'17.9\n{"ar":[41,2],"bus_numbers":[null],"fan":[null],"hs":[17900],"hs_units":"hs","temp":[55],"uptime":1234,"ver":"6.26.0-cvn"}'
	same "HiveOS: with no temperature to read and an algorithm chosen in the flight sheet" "$(hive_stats 'cpu-temp() { return 1; }' 'CUSTOM_ALGO=randomx')" \
		$'17.9\n{"algo":"randomx","ar":[41,2],"bus_numbers":[null],"fan":[null],"hs":[17900],"hs_units":"hs","temp":[null],"uptime":1234,"ver":"6.26.0-cvn"}'

	cp "$here/testdata/summary_first_moments.json" "$web/2/summary"
	same "mmpOS: a miner in its first moments is reported at nought" "$(bash "$mmp/mmp-stats.sh" 1 /dev/null | jq -S -c .)" "$none"
	same "HiveOS: a miner in its first moments is reported at nought" "$(hive_stats 'cpu-temp() { echo 55; }')" \
		$'0\n{"ar":[0,0],"bus_numbers":[null],"fan":[null],"hs":[0],"hs_units":"hs","temp":[55],"uptime":3,"ver":"6.26.0-cvn"}'

	echo "this is not the miner" > "$web/2/summary"
	same "mmpOS: an answer that is not the miner's is reported at nought" "$(bash "$mmp/mmp-stats.sh" 1 /dev/null | jq -S -c .)" "$none"
	same "HiveOS: an answer that is not the miner's is reported as no miner" "$(hive_stats)" $'0\nnull'

	kill "$server_pid" 2> /dev/null
	wait "$server_pid" 2> /dev/null
	server_pid=""
	same "mmpOS: a miner that does not answer is reported at nought" "$(bash "$mmp/mmp-stats.sh" 1 /dev/null | jq -S -c .)" "$none"
	same "HiveOS: a miner that does not answer is reported as no miner" "$(hive_stats)" $'0\nnull'
fi

# --- The result --------------------------------------------------------------

echo
if [[ -n $skipped ]]; then
	if [[ ${RIG_TESTS_ALL:-} == 1 ]]; then
		failures=$((failures + 1))
		echo "FAIL  $skipped"
	else
		echo "SKIPPED: $skipped"
	fi
fi
echo "$passed passed, $failures failed"
[[ $failures -eq 0 ]]
