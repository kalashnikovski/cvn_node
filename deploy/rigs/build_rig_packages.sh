#!/usr/bin/env bash
# Builds the packages that let a rig system run the CVN edition of XMRig:
#
#   xmrig_cvn-6.26.0_2r1.tar.gz          for HiveOS
#   xmrig_cvn-6.26.0_2r1_mmpos.tar.gz    for mmpOS
#   SHA256SUMS_RIG_PACKAGES            the SHA-256 sum of each
#
# Run it from anywhere:
#
#   bash deploy/rigs/build_rig_packages.sh [FOLDER]
#
# The packages are written to FOLDER, or to rig_packages in the folder you
# are in. It needs bash, curl, GNU tar, gzip and sha256sum.
#
# Each package is the miner exactly as the project published it, with the
# few scripts a rig system asks for around it. The miner is fetched from its
# release and its SHA-256 sum is checked against the one written below, which
# is the sum MINING_GUIDE.md gives. Nothing in a package is built here.
#
# The packages come out the same, byte for byte, every time and on every
# machine: files are packed in name order, with one fixed date, owned by
# nobody in particular and with one set of permissions. So anyone can build
# them again and compare with the ones that are published.
#
# For testing only, two settings in the environment replace the miner with a
# stand-in: CVN_XMRIG_TARBALL names a file to use and not fetch, and
# CVN_XMRIG_SHA256 the sum it must have. The script says so when they are used.

set -euo pipefail

MINER_TAG="cvn-6.26.0-2"
MINER_FILE="xmrig-cvn-linux-static-x64.tar.gz"
MINER_SHA256="7782052f46500678aa06d5e798ea8e9b0e9ff0febc51a1048559cb280b67fd8d"
MINER_URL="https://github.com/kalashnikovski/cvn-xmrig/releases/download/$MINER_TAG/$MINER_FILE"

# The packages' version: the miner's tag, without the dash HiveOS would read
# as the end of the miner's name, and then a revision of the packages' own.
#
# RAISE THE REVISION (r1, r2, ...) WITH EVERY CHANGE TO A FILE THAT GOES INTO
# A PACKAGE. A rig that has installed a package never fetches another under
# the same file name: HiveOS goes by the name alone, and mmpOS by the address.
# A mended package under an old name would reach nobody who already has it.
# The same version is written in hiveos/h-manifest.conf and
# mmpos/mmp-external.conf, and this script refuses to build if they differ.
PACKAGE_VERSION="6.26.0_2r1"
# The date given to every file in a package: when the miner was released.
PACKAGE_TIME="2026-11-14 04:46:52Z"

HIVE_PACKAGE="xmrig_cvn-$PACKAGE_VERSION.tar.gz"
MMP_PACKAGE="xmrig_cvn-${PACKAGE_VERSION}_mmpos.tar.gz"
SUMS_FILE="SHA256SUMS_RIG_PACKAGES"

stop() {
	echo "build_rig_packages: $1" >&2
	exit 1
}

sum_of() {
	sha256sum "$1" | cut -d' ' -f1
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=${1:-rig_packages}
mkdir -p "$out"
out=$(cd "$out" && pwd)

work=$(mktemp -d)
trap 'rm -r -f "$work"' EXIT

# The sum written above must be the one the mining guide publishes for the
# miner. Where the guide is at hand, as it is in the repository, hold the two
# together, so that one cannot change without the other.
guide="$here/../../MINING_GUIDE.md"
if [[ -f $guide ]] && ! grep -q -F "$MINER_SHA256  $MINER_FILE" "$guide"; then
	stop "MINING_GUIDE.md does not give the sum $MINER_SHA256 for $MINER_FILE. This script and the guide must agree."
fi

# --- The miner ---------------------------------------------------------------

miner=${CVN_XMRIG_TARBALL:-}
wanted_sum=${CVN_XMRIG_SHA256:-$MINER_SHA256}
if [[ -z $miner ]]; then
	miner="$work/$MINER_FILE"
	echo "Fetching the miner: $MINER_URL"
	curl --fail --silent --show-error --location --output "$miner" "$MINER_URL"
fi
[[ -f $miner ]] || stop "the miner's archive is not there: $miner"

found_sum=$(sum_of "$miner")
if [[ $found_sum != "$wanted_sum" ]]; then
	stop "the miner's archive has the SHA-256 sum $found_sum, and $wanted_sum was expected. Nothing was built."
fi
if [[ $wanted_sum != "$MINER_SHA256" ]]; then
	echo "NOTE: built from a stand-in for the miner, not from the published one. These packages are for testing only."
fi

mkdir "$work/miner"
tar --force-local -xzf "$miner" -C "$work/miner"
[[ -f $work/miner/xmrig-cvn/xmrig && -f $work/miner/xmrig-cvn/LICENSE ]] ||
	stop "the miner's archive does not hold xmrig-cvn/xmrig and xmrig-cvn/LICENSE"
grep -a -q "XMRig-CVN" "$work/miner/xmrig-cvn/xmrig" ||
	stop "the miner in the archive does not call itself XMRig-CVN"

# --- What goes into each package ---------------------------------------------

grep -q "^CUSTOM_VERSION=$PACKAGE_VERSION\$" "$here/hiveos/h-manifest.conf" ||
	stop "hiveos/h-manifest.conf does not give the version $PACKAGE_VERSION"
grep -q "^EXTERNAL_VERSION=$PACKAGE_VERSION\$" "$here/mmpos/mmp-external.conf" ||
	stop "mmpos/mmp-external.conf does not give the version $PACKAGE_VERSION"

hive="$work/hiveos/xmrig_cvn"
mkdir -p "$hive"
cp "$here/hiveos/h-manifest.conf" "$here/hiveos/h-config.sh" "$here/hiveos/h-run.sh" "$here/hiveos/h-stats.sh" "$hive/"
cp "$work/miner/xmrig-cvn/xmrig" "$work/miner/xmrig-cvn/LICENSE" "$hive/"
cp "$here/PACKAGE_README.md" "$hive/README.txt"

mmp="$work/mmpos"
mkdir -p "$mmp"
cp "$here/mmpos/mmp-external.conf" "$here/mmpos/mmp-launch.sh" "$here/mmpos/mmp-stats.sh" "$mmp/"
cp "$work/miner/xmrig-cvn/xmrig" "$work/miner/xmrig-cvn/LICENSE" "$mmp/"
cp "$here/PACKAGE_README.md" "$mmp/README.txt"

# A script or a settings file with Windows line endings does not work on a
# rig. Git is told to keep these files as they are (.gitattributes); this
# catches a copy that was changed some other way.
for text in "$hive"/h-* "$hive/README.txt" "$mmp"/mmp-* "$mmp/README.txt"; do
	if [[ $(tr -cd '\r' < "$text" | wc -c) -ne 0 ]]; then
		stop "$(basename "$text") has Windows line endings"
	fi
done

# --- Packing -----------------------------------------------------------------

# pack ARCHIVE FOLDER NAME...   packs the named things in FOLDER.
pack() {
	local archive=$1 folder=$2
	shift 2
	tar --format=ustar --sort=name --mtime="$PACKAGE_TIME" \
		--owner=0 --group=0 --numeric-owner --mode=0755 \
		-C "$folder" -cf - "$@" | gzip -n -9 > "$archive"
}

# HiveOS wants one folder, named as the miner is.
pack "$out/$HIVE_PACKAGE" "$work/hiveos" xmrig_cvn
# mmpOS unpacks into a folder of its own, so the files are not in one.
pack "$out/$MMP_PACKAGE" "$work/mmpos" LICENSE README.txt mmp-external.conf mmp-launch.sh mmp-stats.sh xmrig

# --- Looking at what was packed ----------------------------------------------

# holds ARCHIVE NAME...   stops unless the archive holds exactly these names.
holds() {
	local archive=$1
	shift
	local wanted found
	wanted=$(printf '%s\n' "$@" | LC_ALL=C sort)
	found=$(tar --force-local -tzf "$archive" | LC_ALL=C sort)
	if [[ $found != "$wanted" ]]; then
		echo "$found" >&2
		stop "$(basename "$archive") does not hold what it should; what it holds is listed above"
	fi
	# Every file can be run and read by anyone and changed only by its owner.
	if tar --force-local -tzvf "$archive" | grep -v -E '^[d-]rwxr-xr-x '; then
		stop "$(basename "$archive") has files with other permissions, listed above"
	fi
}

holds "$out/$HIVE_PACKAGE" xmrig_cvn/ xmrig_cvn/LICENSE xmrig_cvn/README.txt xmrig_cvn/h-config.sh \
	xmrig_cvn/h-manifest.conf xmrig_cvn/h-run.sh xmrig_cvn/h-stats.sh xmrig_cvn/xmrig
holds "$out/$MMP_PACKAGE" LICENSE README.txt mmp-external.conf mmp-launch.sh mmp-stats.sh xmrig

# The miner in each package is the miner that was fetched, bit for bit.
miner_sum=$(sum_of "$work/miner/xmrig-cvn/xmrig")
mkdir "$work/back_hive" "$work/back_mmp"
tar --force-local -xzf "$out/$HIVE_PACKAGE" -C "$work/back_hive"
tar --force-local -xzf "$out/$MMP_PACKAGE" -C "$work/back_mmp"
[[ $(sum_of "$work/back_hive/xmrig_cvn/xmrig") == "$miner_sum" && $(sum_of "$work/back_mmp/xmrig") == "$miner_sum" ]] ||
	stop "the miner in a package is not the miner that was fetched"

# --- The sums ----------------------------------------------------------------

{
	printf '%s  %s\n' "$(sum_of "$out/$HIVE_PACKAGE")" "$HIVE_PACKAGE"
	printf '%s  %s\n' "$(sum_of "$out/$MMP_PACKAGE")" "$MMP_PACKAGE"
} > "$out/$SUMS_FILE"

echo "Built in $out:"
cat "$out/$SUMS_FILE"
echo "The miner inside both: $miner_sum  xmrig"
