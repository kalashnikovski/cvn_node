#!/usr/bin/env bash
# Starts the CVN edition of XMRig on mmpOS. Put this in the miner profile's
# command line:
#
#   ./mmp-launch.sh --pool HOST:PORT --user CVN_ADDRESS
#
# It also takes --password X and --api-port N, and passes anything else
# straight to XMRig, for example: -t 8 --cpu-priority 2
#
# Where mmpOS fills in a profile's values, the same line can be written with
# its placeholders:
#
#   ./mmp-launch.sh --pool %pool_server%:%pool_port% --user %user% --password %password% --api-port %api_port%

cd "$(dirname "$0")" || exit 1

default_api_port=60170
pool=""
user=""
password="x"
api_port=$default_api_port
extra=()

while [[ $# -gt 0 ]]; do
	case $1 in
	--pool | --user | --password | --api-port)
		if [[ $# -lt 2 ]]; then
			echo "xmrig_cvn: $1 needs a value after it."
			exit 1
		fi
		case $1 in
		--pool) pool=$2 ;;
		--user) user=$2 ;;
		--password) password=$2 ;;
		--api-port) api_port=$2 ;;
		esac
		shift 2
		;;
	*)
		extra+=("$1")
		shift
		;;
	esac
done

# A placeholder that mmpOS did not fill in arrives as it was written, with
# its percent signs. Starting the miner with one would only hide the mistake.
if [[ -z $pool || $pool == *%* || $pool == ":" ]]; then
	echo "xmrig_cvn: no pool was given. Write --pool HOST:PORT in the command line."
	exit 1
fi
if [[ -z $user || $user == *%* ]]; then
	echo "xmrig_cvn: no CVN address was given. Write --user CVN_ADDRESS in the command line."
	exit 1
fi
[[ -z $password || $password == *%* ]] && password="x"

# The port the miner answers on when mmp-stats.sh asks for its speed.
if [[ ! $api_port =~ ^[0-9]+$ ]] || ((api_port < 1024 || api_port > 65535)); then
	api_port=$default_api_port
fi
echo "$api_port" > api-port

exec ./xmrig \
	-o "$pool" \
	-u "$user" \
	-p "$password" \
	-a rx/0 \
	--donate-level 0 \
	--keepalive \
	--no-color \
	--print-time 60 \
	--retry-pause 5 \
	--http-host 127.0.0.1 \
	--http-port "$api_port" \
	"${extra[@]}"
