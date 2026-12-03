"""Tests for following Air-Mixer's event stream instead of polling."""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator
from typing import Any
from unittest.mock import patch

import pytest
from homeassistant.core import HomeAssistant
from homeassistant.util import dt as dt_util
from pytest_homeassistant_custom_component.common import (
    MockConfigEntry,
    async_fire_time_changed,
)
from pytest_homeassistant_custom_component.test_util.aiohttp import (
    AiohttpClientMocker,
)

from custom_components.airmixer.api import (
    AirMixerClient,
    AirMixerConnectionError,
    _parse_event,
)
from custom_components.airmixer.const import SCAN_INTERVAL, STREAM_SCAN_INTERVAL

from .conftest import CLIENTS, calls

KITCHEN = "media_player.kitchen"


class Stream:
    """Stands in for AirMixerClient.events: the test decides what it sends."""

    def __init__(self) -> None:
        self.queue: asyncio.Queue[Any] = asyncio.Queue()
        self.opened = 0

    async def events(self) -> AsyncIterator[tuple[str, Any]]:
        self.opened += 1
        while True:
            item = await self.queue.get()
            if isinstance(item, Exception):
                raise item
            yield item

    async def send(self, hass: HomeAssistant, name: str, data: Any) -> None:
        self.queue.put_nowait((name, data))
        await hass.async_block_till_done()
        await asyncio.sleep(0)
        await hass.async_block_till_done()


@pytest.fixture
def stream() -> AsyncIterator[Stream]:
    """Give the integration an event stream the test feeds."""
    s = Stream()
    with patch.object(AirMixerClient, "events", lambda self: s.events()):
        yield s


async def test_events_update_state_without_polling(
    hass: HomeAssistant,
    stream: Stream,
    setup: MockConfigEntry,
    server: AiohttpClientMocker,
    routes: list[dict[str, Any]],
) -> None:
    """A change on the server shows at once, and polling slows down."""
    coordinator = setup.runtime_data
    assert hass.states.get(KITCHEN).attributes["volume_level"] == 0.4

    louder = [{**c, "volume": 0.9} if c["id"] == "client-k" else c for c in CLIENTS]
    await stream.send(hass, "clients", louder)
    assert hass.states.get(KITCHEN).attributes["volume_level"] == 0.9
    assert coordinator.update_interval == STREAM_SCAN_INTERVAL

    await stream.send(
        hass,
        "routes",
        [{"source_name": "Jazz FM", "dest_names": ["Kitchen"], "enabled": True}],
    )
    assert hass.states.get(KITCHEN).attributes["source"] == "Jazz FM"
    assert hass.states.get(KITCHEN).attributes["media_title"] == "So What"

    await stream.send(
        hass,
        "status",
        {"version": "1.2.4", "adapters": [{"id": "server-r", "now_playing": {}}]},
    )
    assert "media_title" not in hass.states.get(KITCHEN).attributes
    assert coordinator.data.version == "1.2.4"

    # Something unknown or malformed changes nothing.
    await stream.send(hass, "weather", {"sky": "blue"})
    await stream.send(hass, "clients", [{"name": "no id"}])
    assert hass.states.get(KITCHEN).attributes["volume_level"] == 0.9

    # No poll in the time five used to happen.
    polls = len(calls(server, "get", "/api/clients"))
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL * 3)
    await hass.async_block_till_done()
    assert len(calls(server, "get", "/api/clients")) == polls


@pytest.fixture
def quick_retry() -> AsyncIterator[None]:
    """Reconnect a lost stream without waiting."""
    with patch("custom_components.airmixer.coordinator.STREAM_RETRY_MIN", 0):
        yield


async def test_lost_stream_falls_back_to_polling(
    hass: HomeAssistant,
    quick_retry: None,
    stream: Stream,
    setup: MockConfigEntry,
    server: AiohttpClientMocker,
) -> None:
    """Losing the stream brings polling back until it is connected again."""
    coordinator = setup.runtime_data
    await stream.send(hass, "clients", CLIENTS)
    assert coordinator.update_interval == STREAM_SCAN_INTERVAL
    assert stream.opened == 1
    polls = len(calls(server, "get", "/api/clients"))

    stream.queue.put_nowait(AirMixerConnectionError("gone"))
    await hass.async_block_till_done()
    await asyncio.sleep(0)
    await hass.async_block_till_done()
    assert coordinator.update_interval == SCAN_INTERVAL
    assert len(calls(server, "get", "/api/clients")) == polls + 1
    assert stream.opened == 2

    # Connected, but polling stays quick until the stream says something.
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL)
    await hass.async_block_till_done()
    assert len(calls(server, "get", "/api/clients")) == polls + 2

    await stream.send(hass, "clients", CLIENTS)
    assert coordinator.update_interval == STREAM_SCAN_INTERVAL


async def test_no_event_stream_keeps_polling(
    hass: HomeAssistant, setup: MockConfigEntry, server: AiohttpClientMocker
) -> None:
    """An older server without /api/events is polled as before."""
    assert len(calls(server, "get", "/api/events")) == 1
    assert setup.runtime_data.update_interval == SCAN_INTERVAL
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL)
    await hass.async_block_till_done()
    assert len(calls(server, "get", "/api/events")) == 1


def test_parse_event() -> None:
    """Server-sent events are read; comments and junk are skipped."""
    assert _parse_event(b'event: clients\ndata: [{"id": "a"}]') == (
        "clients",
        [{"id": "a"}],
    )
    assert _parse_event(b": ping") is None
    assert _parse_event(b"event: clients\ndata: {not json") is None
    assert _parse_event(b"data: 1") is None
