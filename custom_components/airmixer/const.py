"""Constants for the Air-Mixer integration."""

from datetime import timedelta
from typing import Final

DOMAIN: Final = "airmixer"
DEFAULT_PORT: Final = 9001
SCAN_INTERVAL: Final = timedelta(seconds=5)
# While the event stream is connected, polling is only a safety net.
STREAM_SCAN_INTERVAL: Final = timedelta(minutes=1)
# How long to wait before reconnecting a lost event stream, at first and
# at most.
STREAM_RETRY_MIN: Final = 5.0
STREAM_RETRY_MAX: Final = 60.0

CONF_API_TOKEN: Final = "api_token"

MODE_MIX: Final = "mix"
MODE_DUCK: Final = "duck"
MODE_INTERRUPT: Final = "interrupt"
MODES: Final = [MODE_MIX, MODE_DUCK, MODE_INTERRUPT]

ATTR_MODE: Final = "mode"
ATTR_VOLUME: Final = "volume"
ATTR_DUCK_LEVEL: Final = "duck_level"
ATTR_REPEAT: Final = "repeat"
ATTR_LOOP: Final = "loop"
ATTR_MAX_DURATION: Final = "max_duration"
ATTR_TITLE: Final = "title"
ATTR_WAIT: Final = "wait"

SERVICE_ANNOUNCE: Final = "announce"
SERVICE_STOP: Final = "stop"
