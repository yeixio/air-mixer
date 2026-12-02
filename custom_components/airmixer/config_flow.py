"""Config flow for Air-Mixer."""

from __future__ import annotations

from collections.abc import Mapping
from typing import Any

import voluptuous as vol
from homeassistant.config_entries import ConfigFlow, ConfigFlowResult
from homeassistant.const import CONF_HOST, CONF_PORT
from homeassistant.helpers.aiohttp_client import async_get_clientsession

from .api import (
    AirMixerAuthError,
    AirMixerClient,
    AirMixerConnectionError,
    AirMixerError,
)
from .const import CONF_API_TOKEN, DEFAULT_PORT, DOMAIN

STEP_USER_SCHEMA = vol.Schema(
    {
        vol.Required(CONF_HOST): str,
        vol.Required(CONF_PORT, default=DEFAULT_PORT): vol.All(
            vol.Coerce(int), vol.Range(min=1, max=65535)
        ),
        vol.Optional(CONF_API_TOKEN): str,
    }
)
REAUTH_SCHEMA = vol.Schema({vol.Required(CONF_API_TOKEN): str})


class AirMixerConfigFlow(ConfigFlow, domain=DOMAIN):
    """Ask for the Air-Mixer server's address and check it answers."""

    VERSION = 1

    async def async_step_user(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Handle the user step."""
        errors: dict[str, str] = {}
        if user_input is not None:
            host = user_input[CONF_HOST].strip()
            port = user_input[CONF_PORT]
            await self.async_set_unique_id(f"{host.lower()}:{port}")
            self._abort_if_unique_id_configured()
            token = (user_input.get(CONF_API_TOKEN) or "").strip()
            client = AirMixerClient(
                async_get_clientsession(self.hass), host, port, token or None
            )
            try:
                health = await client.health()
                if health.get("status") == "ok":
                    # Health needs no sign-in; this does when a password is set.
                    await client.status()
            except AirMixerAuthError:
                errors["base"] = "invalid_auth"
            except AirMixerConnectionError:
                errors["base"] = "cannot_connect"
            except AirMixerError:
                errors["base"] = "unknown"
            else:
                if health.get("status") != "ok":
                    errors["base"] = "unhealthy"
                else:
                    data = {CONF_HOST: host, CONF_PORT: port}
                    if token:
                        data[CONF_API_TOKEN] = token
                    return self.async_create_entry(
                        title=f"Air-Mixer ({host})", data=data
                    )
        return self.async_show_form(
            step_id="user",
            data_schema=self.add_suggested_values_to_schema(
                STEP_USER_SCHEMA, user_input
            ),
            errors=errors,
        )

    async def async_step_reauth(
        self, entry_data: Mapping[str, Any]
    ) -> ConfigFlowResult:
        """Air-Mixer started asking for a token, or refused the stored one."""
        return await self.async_step_reauth_confirm()

    async def async_step_reauth_confirm(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Ask for an API token and check it."""
        errors: dict[str, str] = {}
        entry = self._get_reauth_entry()
        if user_input is not None:
            token = user_input[CONF_API_TOKEN].strip()
            client = AirMixerClient(
                async_get_clientsession(self.hass),
                entry.data[CONF_HOST],
                entry.data[CONF_PORT],
                token,
            )
            try:
                await client.status()
            except AirMixerAuthError:
                errors["base"] = "invalid_auth"
            except AirMixerConnectionError:
                errors["base"] = "cannot_connect"
            except AirMixerError:
                errors["base"] = "unknown"
            else:
                return self.async_update_reload_and_abort(
                    entry, data_updates={CONF_API_TOKEN: token}
                )
        return self.async_show_form(
            step_id="reauth_confirm", data_schema=REAUTH_SCHEMA, errors=errors
        )
