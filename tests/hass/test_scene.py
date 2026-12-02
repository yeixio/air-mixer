"""Tests for the Air-Mixer scene entities."""

from typing import Any

from homeassistant.components.scene import DOMAIN as SCENE_DOMAIN
from homeassistant.const import ATTR_ENTITY_ID, SERVICE_TURN_ON
from homeassistant.core import HomeAssistant
from homeassistant.util import dt as dt_util
from pytest_homeassistant_custom_component.common import (
    MockConfigEntry,
    async_fire_time_changed,
)
from pytest_homeassistant_custom_component.test_util.aiohttp import (
    AiohttpClientMocker,
)

from custom_components.airmixer.const import SCAN_INTERVAL

from .conftest import calls

MOVIE = "scene.air_mixer_movie_night"


async def test_scene_activates(
    hass: HomeAssistant, setup: MockConfigEntry, server: AiohttpClientMocker
) -> None:
    """A saved scene is an entity, and turning it on recalls it."""
    assert hass.states.get(MOVIE) is not None
    await hass.services.async_call(
        SCENE_DOMAIN, SERVICE_TURN_ON, {ATTR_ENTITY_ID: MOVIE}, blocking=True
    )
    assert len(calls(server, "post", "/api/scenes/scene-1/apply")) == 1


async def test_scenes_come_and_go(
    hass: HomeAssistant, setup: MockConfigEntry, scenes: list[dict[str, Any]]
) -> None:
    """New scenes appear and deleted ones are removed."""
    scenes.append({"id": "scene-2", "name": "Morning", "speakers": []})
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL)
    await hass.async_block_till_done()
    assert hass.states.get("scene.air_mixer_morning") is not None

    del scenes[0]
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL)
    await hass.async_block_till_done()
    assert hass.states.get(MOVIE) is None
    assert hass.states.get("scene.air_mixer_morning") is not None
