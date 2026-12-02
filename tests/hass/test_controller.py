"""Tests for controlling speakers: volume, source, power, grouping, now playing."""

from typing import Any

import pytest
from homeassistant.components.media_player import (
    ATTR_GROUP_MEMBERS,
    ATTR_INPUT_SOURCE,
    ATTR_INPUT_SOURCE_LIST,
    ATTR_MEDIA_ALBUM_NAME,
    ATTR_MEDIA_ARTIST,
    ATTR_MEDIA_TITLE,
    ATTR_MEDIA_VOLUME_LEVEL,
    SERVICE_JOIN,
    SERVICE_SELECT_SOURCE,
    SERVICE_UNJOIN,
    MediaPlayerEntityFeature,
)
from homeassistant.components.media_player import (
    DOMAIN as MP_DOMAIN,
)
from homeassistant.const import (
    ATTR_ENTITY_ID,
    ATTR_SUPPORTED_FEATURES,
    SERVICE_TURN_OFF,
    SERVICE_TURN_ON,
    SERVICE_VOLUME_SET,
)
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError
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

KITCHEN = "media_player.kitchen"
DEN = "media_player.den"
ALL = "media_player.air_mixer_all_outputs"


def route(source: str, *outputs: str, flowing: bool = True) -> dict[str, Any]:
    """A route as GET /api/routes gives it."""
    return {
        "id": f"route-{source}",
        "source_name": source,
        "dest_names": list(outputs),
        "active_dests": list(outputs),
        "enabled": True,
        "flowing": flowing,
    }


async def refresh(hass: HomeAssistant) -> None:
    async_fire_time_changed(hass, dt_util.utcnow() + SCAN_INTERVAL)
    await hass.async_block_till_done()


async def test_features_volume_and_sources(
    hass: HomeAssistant, setup: MockConfigEntry
) -> None:
    """A speaker has a volume and a list of sources; the all-outputs player doesn't."""
    kitchen = hass.states.get(KITCHEN)
    features = kitchen.attributes[ATTR_SUPPORTED_FEATURES]
    for feature in (
        MediaPlayerEntityFeature.VOLUME_SET,
        MediaPlayerEntityFeature.SELECT_SOURCE,
        MediaPlayerEntityFeature.TURN_OFF,
        MediaPlayerEntityFeature.GROUPING,
    ):
        assert features & feature
    assert kitchen.attributes[ATTR_MEDIA_VOLUME_LEVEL] == 0.4
    # Sources that are switched off are not offered.
    assert kitchen.attributes[ATTR_INPUT_SOURCE_LIST] == ["AirPlay", "Jazz FM"]
    assert ATTR_INPUT_SOURCE not in kitchen.attributes
    everywhere = hass.states.get(ALL).attributes[ATTR_SUPPORTED_FEATURES]
    assert not everywhere & MediaPlayerEntityFeature.SELECT_SOURCE


async def test_source_and_now_playing(
    hass: HomeAssistant, setup: MockConfigEntry, routes: list[dict[str, Any]]
) -> None:
    """A speaker playing a source shows the source and its track."""
    routes.append(route("Jazz FM", "Kitchen"))
    await refresh(hass)
    kitchen = hass.states.get(KITCHEN)
    assert kitchen.state == "playing"
    assert kitchen.attributes[ATTR_INPUT_SOURCE] == "Jazz FM"
    assert kitchen.attributes[ATTR_MEDIA_TITLE] == "So What"
    assert kitchen.attributes[ATTR_MEDIA_ARTIST] == "Miles Davis"
    assert kitchen.attributes[ATTR_MEDIA_ALBUM_NAME] == "Kind of Blue"
    assert "entity_picture" in kitchen.attributes
    assert hass.states.get(DEN).state == "idle"

    # A source that is silent leaves the speaker idle, with its source.
    routes[0]["flowing"] = False
    await refresh(hass)
    kitchen = hass.states.get(KITCHEN)
    assert kitchen.state == "idle"
    assert kitchen.attributes[ATTR_INPUT_SOURCE] == "Jazz FM"


async def test_volume_source_and_power(
    hass: HomeAssistant, setup: MockConfigEntry, server: AiohttpClientMocker
) -> None:
    """The actions call the speaker's API."""
    target = {ATTR_ENTITY_ID: KITCHEN}
    await hass.services.async_call(
        MP_DOMAIN,
        SERVICE_VOLUME_SET,
        {**target, ATTR_MEDIA_VOLUME_LEVEL: 0.7},
        blocking=True,
    )
    assert calls(server, "put", "/api/clients/client-k/volume")[-1][2] == {
        "volume": 0.7
    }
    await hass.services.async_call(
        MP_DOMAIN,
        SERVICE_SELECT_SOURCE,
        {**target, ATTR_INPUT_SOURCE: "Jazz FM"},
        blocking=True,
    )
    assert calls(server, "put", "/api/clients/client-k/source")[-1][2] == {
        "source": "Jazz FM"
    }
    await hass.services.async_call(MP_DOMAIN, SERVICE_TURN_OFF, target, blocking=True)
    assert calls(server, "put", "/api/clients/client-k")[-1][2] == {"enabled": False}
    await hass.services.async_call(
        MP_DOMAIN,
        SERVICE_TURN_ON,
        {ATTR_ENTITY_ID: "media_player.garage"},
        blocking=True,
    )
    assert calls(server, "put", "/api/clients/client-g")[-1][2] == {"enabled": True}


async def test_grouping(
    hass: HomeAssistant,
    setup: MockConfigEntry,
    server: AiohttpClientMocker,
    routes: list[dict[str, Any]],
) -> None:
    """Joining makes the others play the leader's source."""
    # Nothing to join while the leader plays nothing.
    with pytest.raises(HomeAssistantError):
        await hass.services.async_call(
            MP_DOMAIN,
            SERVICE_JOIN,
            {ATTR_ENTITY_ID: KITCHEN, ATTR_GROUP_MEMBERS: [DEN]},
            blocking=True,
        )
    routes.append(route("Jazz FM", "Kitchen"))
    await refresh(hass)
    assert not hass.states.get(KITCHEN).attributes.get(ATTR_GROUP_MEMBERS)

    await hass.services.async_call(
        MP_DOMAIN,
        SERVICE_JOIN,
        {ATTR_ENTITY_ID: KITCHEN, ATTR_GROUP_MEMBERS: [DEN]},
        blocking=True,
    )
    assert calls(server, "put", "/api/clients/client-d/source")[-1][2] == {
        "source": "Jazz FM"
    }
    assert not calls(server, "put", "/api/clients/client-k/source")

    routes[0]["dest_names"] = ["Kitchen", "Den"]
    await refresh(hass)
    assert hass.states.get(KITCHEN).attributes[ATTR_GROUP_MEMBERS] == [KITCHEN, DEN]
    assert hass.states.get(DEN).attributes[ATTR_GROUP_MEMBERS] == [DEN, KITCHEN]

    # The all-outputs player is not a speaker to group.
    with pytest.raises(HomeAssistantError):
        await hass.services.async_call(
            MP_DOMAIN,
            SERVICE_JOIN,
            {ATTR_ENTITY_ID: KITCHEN, ATTR_GROUP_MEMBERS: [ALL]},
            blocking=True,
        )

    await hass.services.async_call(
        MP_DOMAIN, SERVICE_UNJOIN, {ATTR_ENTITY_ID: DEN}, blocking=True
    )
    assert calls(server, "put", "/api/clients/client-d/source")[-1][2] == {"source": ""}
