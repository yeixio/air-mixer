"""A small async client for the Air-Mixer REST API (see docs/API.md)."""

from __future__ import annotations

import json as jsonlib
from collections.abc import AsyncIterator
from typing import Any

import aiohttp


class AirMixerError(Exception):
    """Air-Mixer returned an error or could not be reached."""


class AirMixerConnectionError(AirMixerError):
    """Air-Mixer could not be reached."""


class AirMixerAuthError(AirMixerError):
    """Air-Mixer wants an API token, or refused the one it was given."""


class AirMixerNoEventsError(AirMixerError):
    """This Air-Mixer is too old to have an event stream."""


class AirMixerClient:
    """Talks to one Air-Mixer server."""

    def __init__(
        self,
        session: aiohttp.ClientSession,
        host: str,
        port: int,
        token: str | None = None,
    ) -> None:
        """Initialize the client. The token is only needed if a password is set."""
        self._session = session
        self.base_url = f"http://{host}:{port}"
        self._headers = {"Authorization": f"Bearer {token}"} if token else None

    async def _request(
        self,
        method: str,
        path: str,
        *,
        json: dict[str, Any] | None = None,
        params: dict[str, str] | None = None,
        timeout: float = 10,
    ) -> Any:
        try:
            async with self._session.request(
                method,
                self.base_url + path,
                json=json,
                params=params,
                headers=self._headers,
                timeout=aiohttp.ClientTimeout(total=timeout),
            ) as resp:
                if resp.status == 204:
                    return None
                try:
                    body = await resp.json(content_type=None)
                except ValueError:
                    body = None
                message = body.get("error") if isinstance(body, dict) else None
                if resp.status == 401:
                    raise AirMixerAuthError(message or "an API token is needed")
                if resp.status >= 400:
                    raise AirMixerError(message or f"HTTP {resp.status}")
                return body
        except (aiohttp.ClientError, TimeoutError) as err:
            raise AirMixerConnectionError(
                f"cannot reach Air-Mixer at {self.base_url}: {err}"
            ) from err

    async def events(self) -> AsyncIterator[tuple[str, Any]]:
        """Follow GET /api/events, yielding each event's name and data.

        Every list comes once when the stream opens and again whenever it
        changes. The stream ends by raising: AirMixerConnectionError when
        it is lost, including when the server goes quiet for longer than
        its pings allow.
        """
        try:
            async with self._session.get(
                self.base_url + "/api/events",
                headers=self._headers,
                # The server sends a comment every 15 seconds when idle.
                timeout=aiohttp.ClientTimeout(total=None, sock_read=45),
            ) as resp:
                if resp.status == 401:
                    raise AirMixerAuthError("an API token is needed")
                if resp.status == 404:
                    raise AirMixerNoEventsError("no event stream")
                if resp.status >= 400:
                    raise AirMixerError(f"HTTP {resp.status}")
                buffer = b""
                async for chunk in resp.content.iter_any():
                    buffer += chunk
                    while b"\n\n" in buffer:
                        block, buffer = buffer.split(b"\n\n", 1)
                        event = _parse_event(block)
                        if event is not None:
                            yield event
                raise AirMixerConnectionError("the event stream ended")
        except (aiohttp.ClientError, TimeoutError) as err:
            raise AirMixerConnectionError(
                f"lost the event stream of {self.base_url}: {err}"
            ) from err

    async def health(self) -> dict[str, Any]:
        """Return {"status": "ok", "version": ...}."""
        return await self._request("GET", "/health")

    async def clients(self) -> list[dict[str, Any]]:
        """Return the configured outputs."""
        return await self._request("GET", "/api/clients") or []

    async def servers(self) -> list[dict[str, Any]]:
        """Return the configured sources."""
        return await self._request("GET", "/api/servers") or []

    async def routes(self) -> list[dict[str, Any]]:
        """Return the routes: which source plays on which outputs."""
        return await self._request("GET", "/api/routes") or []

    async def scenes(self) -> list[dict[str, Any]]:
        """Return the saved scenes; none from a server too old to have them."""
        try:
            return await self._request("GET", "/api/scenes") or []
        except (AirMixerAuthError, AirMixerConnectionError):
            raise
        except AirMixerError:
            return []

    async def apply_scene(self, scene_id: str) -> dict[str, Any]:
        """Put a scene's speakers back on their sources and volumes."""
        return await self._request("POST", f"/api/scenes/{scene_id}/apply") or {}

    async def set_volume(self, output_id: str, volume: float) -> None:
        """Set an output's own volume, 0 to 1."""
        await self._request(
            "PUT", f"/api/clients/{output_id}/volume", json={"volume": volume}
        )

    async def set_source(self, output_id: str, source: str) -> None:
        """Make an output play one source, by name, or nothing with ""."""
        await self._request(
            "PUT", f"/api/clients/{output_id}/source", json={"source": source}
        )

    async def set_enabled(self, output_id: str, enabled: bool) -> None:
        """Switch an output on or off."""
        await self._request(
            "PUT", f"/api/clients/{output_id}", json={"enabled": enabled}
        )

    async def image(self, path: str) -> tuple[bytes | None, str | None]:
        """Fetch a cover from the server, signed in like every other call."""
        try:
            async with self._session.get(
                self.base_url + path,
                headers=self._headers,
                timeout=aiohttp.ClientTimeout(total=10),
            ) as resp:
                if resp.status != 200:
                    return None, None
                return await resp.read(), resp.content_type
        except (aiohttp.ClientError, TimeoutError):
            return None, None

    async def status(self) -> dict[str, Any]:
        """Return the router and adapter status."""
        return await self._request("GET", "/api/status") or {}

    async def playback(self) -> list[dict[str, Any]]:
        """Return the playbacks in progress."""
        body = await self._request("GET", "/api/playback") or {}
        return body.get("playback") or []

    async def play(
        self, request: dict[str, Any], *, wait: bool = False
    ) -> dict[str, Any]:
        """Start a playback. With wait, return when it ends."""
        payload = {**request, "wait": wait}
        # A playback may last up to an hour; when waiting, let it.
        return await self._request(
            "POST", "/api/play", json=payload, timeout=3600 if wait else 30
        )

    async def stop(self, playback_id: str) -> None:
        """Stop one playback."""
        await self._request("DELETE", f"/api/playback/{playback_id}")

    async def stop_output(self, output: str) -> int:
        """Stop playback on one output, by ID or name."""
        body = await self._request("DELETE", "/api/playback", params={"output": output})
        return int((body or {}).get("stopped", 0))

    async def stop_all(self) -> int:
        """Stop every playback."""
        body = await self._request("DELETE", "/api/playback")
        return int((body or {}).get("stopped", 0))


def _parse_event(block: bytes) -> tuple[str, Any] | None:
    """Read one server-sent event; None for a comment or anything unreadable."""
    name, data = "", []
    for line in block.decode("utf-8", "replace").split("\n"):
        if line.startswith("event:"):
            name = line[6:].strip()
        elif line.startswith("data:"):
            data.append(line[5:].removeprefix(" "))
    if not name or not data:
        return None
    try:
        return name, jsonlib.loads("\n".join(data))
    except ValueError:
        return None
