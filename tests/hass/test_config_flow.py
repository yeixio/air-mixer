"""Tests for the Air-Mixer config flow."""

from homeassistant.config_entries import SOURCE_USER
from homeassistant.const import CONF_HOST, CONF_PORT
from homeassistant.core import HomeAssistant
from homeassistant.data_entry_flow import FlowResultType
from pytest_homeassistant_custom_component.common import MockConfigEntry
from pytest_homeassistant_custom_component.test_util.aiohttp import (
    AiohttpClientMocker,
)

from custom_components.airmixer.const import CONF_API_TOKEN, DOMAIN

from .conftest import BASE, calls


async def test_user_flow(hass: HomeAssistant, server: AiohttpClientMocker) -> None:
    """A reachable server creates an entry."""
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    assert result["type"] is FlowResultType.FORM
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: " airmixer.local ", CONF_PORT: 9001}
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert result["data"] == {CONF_HOST: "airmixer.local", CONF_PORT: 9001}
    assert result["result"].unique_id == "airmixer.local:9001"

    # The same server again is refused.
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: "AirMixer.local", CONF_PORT: 9001}
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "already_configured"


async def test_cannot_connect(
    hass: HomeAssistant, aioclient_mock: AiohttpClientMocker
) -> None:
    """An unreachable server shows an error, and retrying works."""
    aioclient_mock.get(f"{BASE}/health", exc=TimeoutError())
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: "airmixer.local", CONF_PORT: 9001}
    )
    assert result["type"] is FlowResultType.FORM
    assert result["errors"] == {"base": "cannot_connect"}

    aioclient_mock.clear_requests()
    aioclient_mock.get(f"{BASE}/health", json={"status": "ok"})
    aioclient_mock.get(f"{BASE}/api/status", json={})
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: "airmixer.local", CONF_PORT: 9001}
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY


async def test_unhealthy(
    hass: HomeAssistant, aioclient_mock: AiohttpClientMocker
) -> None:
    """A server that reports a problem shows an error."""
    aioclient_mock.get(
        f"{BASE}/health", status=503, json={"status": "unhealthy", "error": "db"}
    )
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: "airmixer.local", CONF_PORT: 9001}
    )
    assert result["errors"] == {"base": "unknown"}


UNAUTHORIZED = {"error": "Sign in to use Air-Mixer", "code": "unauthorized"}


async def test_api_token(
    hass: HomeAssistant, aioclient_mock: AiohttpClientMocker
) -> None:
    """A server with a password needs a token, which is stored and sent."""
    aioclient_mock.get(f"{BASE}/health", json={"status": "ok"})
    aioclient_mock.get(f"{BASE}/api/status", status=401, json=UNAUTHORIZED)
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_HOST: "airmixer.local", CONF_PORT: 9001}
    )
    assert result["type"] is FlowResultType.FORM
    assert result["errors"] == {"base": "invalid_auth"}

    aioclient_mock.clear_requests()
    aioclient_mock.get(f"{BASE}/health", json={"status": "ok"})
    aioclient_mock.get(f"{BASE}/api/status", json={})
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"],
        {CONF_HOST: "airmixer.local", CONF_PORT: 9001, CONF_API_TOKEN: " amx_abc "},
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert result["data"] == {
        CONF_HOST: "airmixer.local",
        CONF_PORT: 9001,
        CONF_API_TOKEN: "amx_abc",
    }
    sent = calls(aioclient_mock, "get", "/api/status")
    assert sent[-1][3]["Authorization"] == "Bearer amx_abc"


async def test_reauth(
    hass: HomeAssistant, aioclient_mock: AiohttpClientMocker, entry: MockConfigEntry
) -> None:
    """When Air-Mixer starts asking for a token, the entry asks for one."""
    aioclient_mock.get(f"{BASE}/api/clients", status=401, json=UNAUTHORIZED)
    aioclient_mock.get(f"{BASE}/api/status", status=401, json=UNAUTHORIZED)
    entry.add_to_hass(hass)
    assert not await hass.config_entries.async_setup(entry.entry_id)
    await hass.async_block_till_done()
    flows = hass.config_entries.flow.async_progress_by_handler(DOMAIN)
    assert len(flows) == 1
    assert flows[0]["step_id"] == "reauth_confirm"

    result = await hass.config_entries.flow.async_configure(
        flows[0]["flow_id"], {CONF_API_TOKEN: "amx_wrong"}
    )
    assert result["errors"] == {"base": "invalid_auth"}

    aioclient_mock.clear_requests()
    aioclient_mock.get(f"{BASE}/api/clients", json=[])
    aioclient_mock.get(f"{BASE}/api/status", json={})
    aioclient_mock.get(f"{BASE}/api/playback", json={"playback": []})
    result = await hass.config_entries.flow.async_configure(
        flows[0]["flow_id"], {CONF_API_TOKEN: "amx_right"}
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "reauth_successful"
    await hass.async_block_till_done()
    assert entry.data[CONF_API_TOKEN] == "amx_right"
