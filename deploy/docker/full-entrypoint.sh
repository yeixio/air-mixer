#!/bin/sh
# Entrypoint of the "full" image. The AirPlay 2 input runs shairport-sync,
# which needs Avahi (over D-Bus) to announce itself and nqptp for timing.
# Those are started here, as root, and Air-Mixer then runs as the airmixer
# user. A D-Bus or Avahi socket mounted from the host is used as it is.
#
#   AIRMIXER_AVAHI=0   don't start D-Bus and Avahi
#   AIRMIXER_NQPTP=0   don't start nqptp (one already runs on this host)
set -e

if [ "$(id -u)" != 0 ]; then
  echo "airmixer: not started as root, so Avahi and nqptp are not started; the AirPlay 2 input needs them" >&2
  exec airmixer "$@"
fi

if [ "${AIRMIXER_AVAHI:-1}" = 1 ]; then
  if [ ! -S /run/dbus/system_bus_socket ]; then
    mkdir -p /run/dbus
    rm -f /run/dbus/dbus.pid
    dbus-uuidgen --ensure
    dbus-daemon --system || echo "airmixer: could not start D-Bus" >&2
  fi
  if [ ! -S /run/avahi-daemon/socket ]; then
    rm -f /run/avahi-daemon/pid
    avahi-daemon --daemonize --no-chroot || echo "airmixer: could not start Avahi; the AirPlay 2 input will not be announced" >&2
  fi
fi

if [ "${AIRMIXER_NQPTP:-1}" = 1 ]; then
  nqptp > /dev/null 2>&1 &
fi

# A data directory mounted from the host may belong to root.
if [ -d "$AIRMIXER_SERVER_DATA_DIR" ] && [ "$(stat -c %u "$AIRMIXER_SERVER_DATA_DIR")" = 0 ]; then
  chown airmixer:airmixer "$AIRMIXER_SERVER_DATA_DIR" || true
fi

exec su-exec airmixer airmixer "$@"
