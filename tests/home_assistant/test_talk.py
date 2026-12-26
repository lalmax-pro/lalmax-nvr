"""An HA admin can talk only to a published camera, with no NVR credentials in the browser."""

from types import SimpleNamespace
from unittest.mock import patch

import pytest
from aiohttp import ClientSession, WSMsgType, WSServerHandshakeError, web
from homeassistant.components.http import KEY_HASS, KEY_HASS_USER

from custom_components.lalmax_nvr.api import NVRClient
from custom_components.lalmax_nvr.talk import NVRTalkView


@pytest.mark.asyncio
async def test_talk_proxy(aiohttp_server):
    frames = []

    async def talk(request):
        assert request.headers["Authorization"].startswith("Basic ")
        ws = web.WebSocketResponse()
        await ws.prepare(request)
        await ws.send_json({"status": "connected", "session_id": "hidden"})
        async for msg in ws:
            frames.append(msg.data)
            break
        return ws

    nvr = web.Application()
    nvr.router.add_get("/api/integrations/home-assistant/streams/door/talk", talk)
    server = await aiohttp_server(nvr)
    async with ClientSession() as session:
        streams = {"door": {"talk_supported": True}}
        coordinator = SimpleNamespace(
            client=NVRClient(session, str(server.make_url("")), "admin", "password"),
            data={"streams": streams},
            last_update_success=True,
        )
        entry = SimpleNamespace(runtime_data=coordinator, entry_id="e", unique_id="nvr")
        entity = SimpleNamespace(
            platform="lalmax_nvr", config_entry_id="e", unique_id="nvr:door"
        )
        user = SimpleNamespace(is_admin=False)

        async def handler(request):
            request[KEY_HASS_USER] = user
            return await NVRTalkView().get(request, "camera.door")

        app = web.Application()
        app[KEY_HASS] = SimpleNamespace(
            config_entries=SimpleNamespace(async_loaded_entries=lambda domain: [entry])
        )
        app.router.add_get("/talk", handler)
        ha = await aiohttp_server(app)
        url = ha.make_url("/talk")
        with patch("custom_components.lalmax_nvr.talk.er.async_get") as registry:
            registry.return_value.async_get.return_value = entity
            with pytest.raises(WSServerHandshakeError) as error:
                await session.ws_connect(url)
            assert error.value.status == 403
            user.is_admin = True
            async with session.ws_connect(url) as ws:
                assert await ws.receive_json() == {"codec": 1027}
                await ws.send_bytes(b"audio")
                assert (await ws.receive(timeout=3)).type == WSMsgType.CLOSE
            assert frames == [b"audio"]
            streams.clear()
            with pytest.raises(WSServerHandshakeError) as error:
                await session.ws_connect(url)
            assert error.value.status == 404
