"""Polls Air-Mixer for outputs, their state and playback."""

from __future__ import annotations

import logging
from dataclasses import dataclass, field
from datetime import datetime
from typing import Any

from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import ConfigEntryAuthFailed
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed
from homeassistant.util import dt as dt_util

from .api import AirMixerAuthError, AirMixerClient, AirMixerError
from .const import DOMAIN, SCAN_INTERVAL

_LOGGER = logging.getLogger(__name__)

type AirMixerConfigEntry = ConfigEntry[AirMixerCoordinator]


@dataclass
class AirMixerData:
    """A snapshot of the server."""

    version: str | None = None
    # Outputs by ID, as returned by GET /api/clients.
    outputs: dict[str, dict[str, Any]] = field(default_factory=dict)
    # Adapter status by ID, from GET /api/status.
    adapters: dict[str, dict[str, Any]] = field(default_factory=dict)
    # Sources by ID, as returned by GET /api/servers.
    sources: dict[str, dict[str, Any]] = field(default_factory=dict)
    # Which source plays where, from GET /api/routes.
    routes: list[dict[str, Any]] = field(default_factory=list)
    # Saved scenes by ID, from GET /api/scenes.
    scenes: dict[str, dict[str, Any]] = field(default_factory=dict)
    # Playbacks in progress.
    playback: list[dict[str, Any]] = field(default_factory=list)
    # When the snapshot was taken.
    fetched_at: datetime | None = None

    def routes_to(self, output_name: str) -> list[dict[str, Any]]:
        """Return the routes that are on and play a source on an output."""
        return [
            r
            for r in self.routes
            if r.get("enabled")
            and not r.get("transient")
            and output_name in (r.get("dest_names") or [])
        ]

    def source_of(self, output_name: str) -> str | None:
        """Return the source an output plays, or the first if it mixes several."""
        routes = self.routes_to(output_name)
        return routes[0].get("source_name") if routes else None

    def now_playing(self, source_name: str | None) -> dict[str, Any]:
        """Return what a source says it is playing; empty if it doesn't say."""
        for source in self.sources.values():
            if source.get("name") == source_name:
                adapter = self.adapters.get(source["id"]) or {}
                return adapter.get("now_playing") or {}
        return {}

    def playback_on(self, output_name: str) -> list[dict[str, Any]]:
        """Return the playbacks that include an output."""
        return [p for p in self.playback if output_name in (p.get("outputs") or [])]


class AirMixerCoordinator(DataUpdateCoordinator[AirMixerData]):
    """Keeps an AirMixerData up to date."""

    config_entry: AirMixerConfigEntry

    def __init__(
        self, hass: HomeAssistant, entry: AirMixerConfigEntry, client: AirMixerClient
    ) -> None:
        """Initialize the coordinator."""
        super().__init__(
            hass,
            _LOGGER,
            config_entry=entry,
            name=DOMAIN,
            update_interval=SCAN_INTERVAL,
        )
        self.client = client

    async def _async_update_data(self) -> AirMixerData:
        try:
            clients = await self.client.clients()
            servers = await self.client.servers()
            routes = await self.client.routes()
            scenes = await self.client.scenes()
            status = await self.client.status()
            playback = await self.client.playback()
        except AirMixerAuthError as err:
            # Starts the flow that asks for an API token.
            raise ConfigEntryAuthFailed(str(err)) from err
        except AirMixerError as err:
            raise UpdateFailed(str(err)) from err
        return AirMixerData(
            version=status.get("version"),
            outputs={c["id"]: c for c in clients},
            sources={s["id"]: s for s in servers},
            routes=routes,
            scenes={s["id"]: s for s in scenes},
            adapters={a["id"]: a for a in status.get("adapters") or []},
            playback=playback,
            fetched_at=dt_util.utcnow(),
        )
