"""Scene entities: one per scene saved in Air-Mixer."""

from __future__ import annotations

from typing import Any

from homeassistant.components.scene import Scene
from homeassistant.core import HomeAssistant, callback
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers import entity_registry as er
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import AirMixerError
from .const import DOMAIN
from .coordinator import AirMixerConfigEntry, AirMixerCoordinator


async def async_setup_entry(
    hass: HomeAssistant,
    entry: AirMixerConfigEntry,
    async_add_entities: AddConfigEntryEntitiesCallback,
) -> None:
    """Add an entity for every scene, and follow scenes as they come and go."""
    coordinator = entry.runtime_data
    known: dict[str, AirMixerScene] = {}

    @callback
    def sync() -> None:
        scenes = coordinator.data.scenes
        new = [
            AirMixerScene(coordinator, scene_id)
            for scene_id in scenes
            if scene_id not in known
        ]
        known.update((e.scene_id, e) for e in new)
        if new:
            async_add_entities(new)
        # A scene deleted in Air-Mixer leaves Home Assistant too.
        registry = er.async_get(hass)
        for scene_id in [s for s in known if s not in scenes]:
            entity = known.pop(scene_id)
            if entity.entity_id and registry.async_get(entity.entity_id):
                registry.async_remove(entity.entity_id)

    sync()
    entry.async_on_unload(coordinator.async_add_listener(sync))


class AirMixerScene(CoordinatorEntity[AirMixerCoordinator], Scene):
    """A scene saved in Air-Mixer: what its speakers play, and how loud."""

    _attr_has_entity_name = True

    def __init__(self, coordinator: AirMixerCoordinator, scene_id: str) -> None:
        """Initialize the entity."""
        super().__init__(coordinator)
        self.scene_id = scene_id
        self._attr_unique_id = f"{coordinator.config_entry.entry_id}_{scene_id}"
        # The server's device, named here too: whichever platform is set up
        # first creates it.
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, coordinator.config_entry.entry_id)},
            name="Air-Mixer",
            manufacturer="Air-Mixer",
            model="Air-Mixer server",
        )

    @property
    def name(self) -> str | None:
        """The scene's name in Air-Mixer."""
        scene = self.coordinator.data.scenes.get(self.scene_id)
        return scene["name"] if scene else None

    @property
    def available(self) -> bool:
        """Available while the scene exists on the server."""
        return super().available and self.scene_id in self.coordinator.data.scenes

    async def async_activate(self, **kwargs: Any) -> None:
        """Put the scene's speakers back on their sources and volumes."""
        try:
            await self.coordinator.client.apply_scene(self.scene_id)
        except AirMixerError as err:
            raise HomeAssistantError(
                f"Air-Mixer could not turn the scene on: {err}"
            ) from err
        await self.coordinator.async_request_refresh()
