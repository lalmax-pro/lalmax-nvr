"""Relay microphone frames from a signed HA connection to one published camera."""

import asyncio
from pathlib import Path
from urllib.parse import quote

from aiohttp import ClientError, WSMsgType, web
from homeassistant.components.http import (
    KEY_HASS,
    KEY_HASS_USER,
    HomeAssistantView,
    StaticPathConfig,
)
from homeassistant.helpers import entity_registry as er

from .const import CATALOG_PATH, DOMAIN
from .media_source import loaded_entry


async def async_register_talk(hass):
    await hass.http.async_register_static_paths(
        [
            StaticPathConfig(
                "/lalmax_nvr/talk-card.js",
                str(Path(__file__).with_name("talk-card.js")),
                False,
            )
        ]
    )
    hass.http.register_view(NVRTalkView())


class NVRTalkView(HomeAssistantView):
    url = "/api/lalmax_nvr/talk/{entity_id}"
    name = "api:lalmax_nvr:talk"
    requires_auth = True

    async def get(self, request, entity_id):
        if not request[KEY_HASS_USER].is_admin:
            raise web.HTTPForbidden
        hass = request.app[KEY_HASS]
        entity = er.async_get(hass).async_get(entity_id)
        if (
            not entity
            or entity.platform != DOMAIN
            or not entity_id.startswith("camera.")
        ):
            raise web.HTTPNotFound
        entry = loaded_entry(hass, entity.config_entry_id)
        if not entry or not entity.unique_id.startswith(f"{entry.unique_id}:"):
            raise web.HTTPNotFound
        sid = entity.unique_id[len(entry.unique_id) + 1 :]
        coordinator = entry.runtime_data
        if not coordinator.data["streams"].get(sid, {}).get("talk_supported"):
            raise web.HTTPNotFound
        ws = web.WebSocketResponse(max_msg_size=4096, heartbeat=15)
        if not ws.can_prepare(request).ok:
            raise web.HTTPBadRequest
        await ws.prepare(request)
        client = coordinator.client
        endpoint = f"{client.url}/{CATALOG_PATH}/streams/{quote(sid, safe='')}/talk"
        try:
            async with asyncio.timeout(300):
                async with client.session.ws_connect(
                    endpoint, auth=client.auth, max_msg_size=4096
                ) as upstream:
                    status = await upstream.receive_json(timeout=35)
                    if (
                        not isinstance(status, dict)
                        or status.get("status") != "connected"
                    ):
                        raise ValueError
                    codec = status.get("speaker_codec", 1027)
                    if codec not in (1024, 1027, 1032):
                        raise ValueError
                    await ws.send_json({"codec": codec})
                    # A camera error or close must also stop the browser microphone.
                    relay = asyncio.create_task(self._relay(ws, upstream, entry, sid))
                    ended = asyncio.create_task(upstream.receive())
                    try:
                        await asyncio.wait(
                            (relay, ended), return_when=asyncio.FIRST_COMPLETED
                        )
                    finally:
                        relay.cancel()
                        ended.cancel()
                        await asyncio.gather(relay, ended, return_exceptions=True)
        except (ClientError, ConnectionError, TimeoutError, TypeError, ValueError):
            await ws.close(code=1011, message=b"Talk unavailable")
        finally:
            await ws.close()
        return ws

    @staticmethod
    async def _relay(ws, upstream, entry, sid):
        coordinator = entry.runtime_data
        while True:
            message = await ws.receive(timeout=10)
            if message.type != WSMsgType.BINARY or not message.data:
                return
            if (
                entry.runtime_data is not coordinator
                or not coordinator.last_update_success
                or not coordinator.data["streams"].get(sid, {}).get("talk_supported")
            ):
                return
            await upstream.send_bytes(message.data)
