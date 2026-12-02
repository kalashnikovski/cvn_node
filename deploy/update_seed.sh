#!/usr/bin/env bash
# Updates a CVN seed node set up with install_seed.sh: fetches the newest
# source, rebuilds, and restarts every seed service on this server.
#
# Run as root:   bash /opt/cvn_node/deploy/update_seed.sh
#
# The chain databases are kept. If a release says a network's chain must be
# started afresh, pass that network's database file to delete first:
#
#   bash /opt/cvn_node/deploy/update_seed.sh cvn_devnet.db
#
# Only a plain file name is accepted. The file is looked for in /opt/cvn_node
# and in each seed's folder under /var/lib/cvn_seed.
#
# To move to one particular release and not the newest source, name its tag:
#
#   CVN_VERSION=v5.0.0 bash /opt/cvn_node/deploy/update_seed.sh
set -euo pipefail

DIR=/opt/cvn_node
if [ "$(id -u)" -ne 0 ]; then
  echo "Run this as root (or with sudo)."; exit 1
fi

# Every name is checked before anything is stopped or built. It must be a
# plain file name ending in .db: letters, digits, _ - and . only, no folder,
# no "..", and not starting with a dot or a dash.
for database in "$@"; do
  case "$database" in
    ''|*[!A-Za-z0-9_.-]*|.*|-*|*..*) bad=yes ;;
    *.db) bad="" ;;
    *) bad=yes ;;
  esac
  if [ -n "$bad" ]; then
    echo "Not changing anything: '$database' is not a database file name. Give a plain name such as cvn_devnet.db: letters, digits, _ - and . only, ending in .db, with no folder in front."; exit 1
  fi
done

# One update at a time. Two at once built the new program into the same file,
# and one of them could stop the seeds and then fail (outside review, round
# 13). The lock is let go when this script ends, however it ends.
if command -v flock >/dev/null 2>&1; then
  exec 9>/run/cvn_update_seed.lock
  if ! flock -n 9; then
    echo "Another update is running on this server. Not changing anything."; exit 1
  fi
fi

echo "== Fetching and building"
# The new program is built beside the old one while the seeds go on running.
# If the source cannot be fetched or does not build, this stops here and the
# seeds are left running the program they had.
git -C "$DIR" fetch --tags --quiet origin
if [ -n "${CVN_VERSION:-}" ]; then
  git -C "$DIR" checkout --quiet "refs/tags/$CVN_VERSION"
else
  git -C "$DIR" checkout --quiet main
  git -C "$DIR" pull --ff-only
fi
# The script running now is the one that was on this server before the lines
# above fetched the newest. The newest takes over from here, once, so that
# whatever it does differently is done in this run and not only in the next.
if [ -z "${CVN_UPDATE_SCRIPT_IS_NEWEST:-}" ]; then
  CVN_UPDATE_SCRIPT_IS_NEWEST=1 exec bash "$DIR/deploy/update_seed.sh" "$@"
fi
(cd "$DIR" && GOTOOLCHAIN=auto GOFLAGS=-buildvcs=false go build -o cvn_node.new .)
# The seed runs as a user of its own and must be able to run the program,
# whatever this server gives new files by default.
chmod 755 "$DIR/cvn_node.new"

echo "== Stopping the seed services"
# Only the services that are switched on. One that was switched off, such
# as the service of a network that has been retired, is left alone.
UNITS=$(systemctl list-unit-files 'cvn-seed-*.service' --state=enabled --no-legend | awk '{print $1}')
# From here until the seeds are started again, anything that fails starts
# them with whatever program is in place. A failure after this point used to
# end the script and leave every seed on the server stopped.
stopped=yes
start_again_if_stopped() {
  if [ -n "$stopped" ]; then
    echo "== Something failed after the seeds were stopped. Starting them again with the program that is in place."
    for unit in $UNITS; do systemctl start "$unit" || true; done
  fi
}
trap start_again_if_stopped EXIT
for unit in $UNITS; do systemctl stop "$unit"; done
mv -f "$DIR/cvn_node.new" "$DIR/cvn_node"

# The memory figure a seed's program is told (install_seed.sh says what it
# is and why) is brought up to date in the service file of a seed that was
# set up with another figure. That one line is changed and nothing else.
SEED_GOMEMLIMIT=250MiB
told=""
for unit in $UNITS; do
  file="/etc/systemd/system/$unit"
  if [ -f "$file" ] && grep -q '^Environment=GOMEMLIMIT=' "$file" && ! grep -qx "Environment=GOMEMLIMIT=$SEED_GOMEMLIMIT" "$file"; then
    sed -i "s/^Environment=GOMEMLIMIT=.*/Environment=GOMEMLIMIT=$SEED_GOMEMLIMIT/" "$file"
    echo "== $unit: the program is now told $SEED_GOMEMLIMIT of memory (it was told another figure)"
    told=yes
  elif [ -f "$file" ] && ! grep -q '^Environment=GOMEMLIMIT=' "$file"; then
    echo "== $unit: its service file has no memory figure in the form install_seed.sh writes; left as it is"
  fi
done
if [ -n "$told" ]; then systemctl daemon-reload; fi

# A seed made by install_seed.sh keeps its database in /var/lib/cvn_seed/NETWORK.
# An older one kept it in $DIR. The name is looked for in both places.
for database in "$@"; do
  echo "== Removing $database"
  removed=""
  for place in "$DIR" /var/lib/cvn_seed/*; do
    if [ -f "$place/$database" ]; then
      rm -f "$place/$database"
      echo "   Removed $place/$database"
      removed=yes
    fi
    # A copy of it that install_seed.sh was cut off while moving goes too,
    # so that it is never finished into place later.
    rm -f "$place/$database.moving"
  done
  if [ -z "$removed" ]; then
    echo "   No file called $database was found, so nothing was removed."
  fi
done

echo "== Starting the seed services"
for unit in $UNITS; do systemctl start "$unit"; done
stopped=""
sleep 5
for unit in $UNITS; do
  systemctl --no-pager --lines=3 status "$unit" || true
done
echo
echo "Updated to: $(git -C "$DIR" log --oneline -1)"
