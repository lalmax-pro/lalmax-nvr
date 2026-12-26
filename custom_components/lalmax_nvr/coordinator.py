"""One catalog poll for all cameras."""

import asyncio
import logging
from collections import deque
from datetime import timedelta

from homeassistant.exceptions import ConfigEntryAuthFailed
from homeassistant.helpers.storage import Store
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed

from .api import CannotConnect, EventCheckpoint, InvalidAuth, NVRClient
from .const import DOMAIN, EVENT_TYPES
from .event_media import notification_urls


def event_store(hass, entry):
    return Store(hass, 1, f"{DOMAIN}.{entry.entry_id}.events")


class NVRCoordinator(DataUpdateCoordinator):
    """Keep publication and connection failures distinct from stream outages."""

    def __init__(self, hass, entry, client: NVRClient) -> None:
        super().__init__(
            hass,
            logging.getLogger(__name__),
            config_entry=entry,
            name=DOMAIN,
            update_interval=timedelta(seconds=30),
            always_update=False,
        )
        self.client = client
        self.events_connected = False
        self._event_listeners = set()
        self._event_task = None
        self._seen_events = deque(maxlen=512)
        self._cursor_store = event_store(hass, entry)
        self._cursor = None
        self._pending_save = False

    def async_add_event_listener(self, listener):
        """Subscribe on HA's event loop; remove the callback with the entity."""
        self._event_listeners.add(listener)
        return lambda: self._event_listeners.discard(listener)

    def _notify_event(self, event=None):
        for listener in tuple(self._event_listeners):
            listener(event)

    def async_start_events(self):
        if self.data.get("events_available"):
            self._event_task = self.config_entry.async_create_background_task(
                self.hass, self._listen_events(), "lalmax_nvr live events"
            )

    def _accept_event(self, event):
        if (
            event.get("instance_id") != self.config_entry.unique_id
            or event.get("stream_id") not in self.data["streams"]
            or type(event.get("id")) is not int
            or event["id"] <= 0
            or event.get("type") not in EVENT_TYPES
            or not isinstance(event.get("labels"), list)
            or not all(isinstance(label, str) for label in event["labels"])
        ):
            return
        key = (event["id"], event["stream_id"])
        if key in self._seen_events:
            return
        self._seen_events.append(key)
        # Own identifiers let automations distinguish multiple NVR instances.
        event = {**event, "config_entry_id": self.config_entry.entry_id}
        event.pop("snapshot_url", None)
        event.pop("playback_url", None)
        payload = {**event, **notification_urls(self.hass, event)}
        if event.get("replayed") is True:
            self.hass.bus.async_fire("lalmax_nvr_event_replayed", payload)
            return
        self.hass.bus.async_fire("lalmax_nvr_event", payload)
        self._notify_event(event)

    def _cursor_data(self):
        self._pending_save = False
        return {"instance_id": self.config_entry.unique_id, "cursor": self._cursor}

    async def _listen_events(self):
        instance = self.config_entry.unique_id
        saved = await self._cursor_store.async_load()
        if isinstance(saved, dict) and saved.get("instance_id") == instance:
            value = saved.get("cursor")
            if type(value) is int and 0 <= value < 2**63:
                self._cursor = value
        delay = 1
        while True:
            try:
                async for event in self.client.events(instance, self._cursor):
                    if event is None:
                        self.events_connected = True
                        self._notify_event()
                        delay = 1
                    elif isinstance(event, EventCheckpoint):
                        self._cursor = event.cursor
                        if not self._pending_save:
                            self._pending_save = True
                            self._cursor_store.async_delay_save(self._cursor_data, 5)
                    else:
                        self._accept_event(event)
            except InvalidAuth:
                await self.async_request_refresh()
                return
            except CannotConnect:
                pass
            finally:
                self.events_connected = False
                self._notify_event()
            await asyncio.sleep(delay)
            delay = min(delay * 2, 30)

    async def async_shutdown(self):
        if provider := getattr(self, "webrtc", None):
            await provider.async_shutdown()
        if self._event_task:
            self._event_task.cancel()
            await asyncio.gather(self._event_task, return_exceptions=True)
            self._event_task = None
            if self._pending_save:
                await self._cursor_store.async_save(self._cursor_data())
        await super().async_shutdown()

    async def _async_update_data(self) -> dict:
        try:
            data = await self.client.catalog()
        except InvalidAuth as err:
            raise ConfigEntryAuthFailed("NVR credentials were rejected") from err
        except CannotConnect as err:
            raise UpdateFailed("NVR catalog is unavailable") from err
        if data["instance_id"] != self.config_entry.unique_id:
            raise UpdateFailed("The address now belongs to a different NVR instance")
        return data
