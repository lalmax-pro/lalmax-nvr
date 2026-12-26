"""Open notification links through HA authentication and the MP4 proxy."""

from collections import deque
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest
from aiohttp import ClientSession, web
from homeassistant.components.http import KEY_HASS
from homeassistant.components.http.auth import async_setup_auth
from homeassistant.helpers.storage import Store

from custom_components.lalmax_nvr import async_setup
from custom_components.lalmax_nvr.api import NVRClient
from custom_components.lalmax_nvr.coordinator import NVRCoordinator


@pytest.mark.asyncio
async def test_event_notification_media(aiohttp_server):
    ready = False
    revoked = False
    clip = "clip"

    async def upstream(request):
        assert request.headers["Authorization"].startswith("Basic ")
        if revoked:
            raise web.HTTPNotFound
        if request.path.endswith("/snapshot"):
            return web.Response(body=b"saved", content_type="image/jpeg")
        if request.path.endswith("/recording"):
            if not ready:
                raise web.HTTPNotFound
            return web.json_response({"recording_id": clip, "offset_seconds": 12.5})
        assert request.path.endswith("/recordings/clip/file")
        return web.Response(body=b"media", content_type="video/mp4")

    nvr_app = web.Application()
    base = "/api/integrations/home-assistant/streams/door"
    for suffix in [
        "/events/1/snapshot",
        "/events/1/recording",
        "/recordings/clip/file",
    ]:
        nvr_app.router.add_get(base + suffix, upstream)
    nvr = await aiohttp_server(nvr_app)
    app = web.Application()
    user = SimpleNamespace(is_active=True, local_only=False)
    refresh = SimpleNamespace(id="content_token", user=user)
    user.refresh_tokens = {refresh.id: refresh}
    coordinator = object.__new__(NVRCoordinator)
    entry = SimpleNamespace(entry_id="entry", unique_id="nvr", runtime_data=coordinator)
    hass = SimpleNamespace(
        data={},
        is_stopping=False,
        bus=SimpleNamespace(async_fire=Mock()),
        config_entries=SimpleNamespace(async_loaded_entries=lambda domain: [entry]),
        auth=SimpleNamespace(
            async_get_user=AsyncMock(return_value=user),
            async_get_refresh_token=lambda token: (
                refresh if token == refresh.id else None
            ),
        ),
        http=SimpleNamespace(
            supervisor_unix_socket_path=None,
            async_register_static_paths=AsyncMock(),
            register_view=lambda view: view.register(hass, app, app.router),
        ),
    )
    app[KEY_HASS] = hass
    with (
        patch.object(Store, "__init__", return_value=None),
        patch.object(Store, "async_load", return_value={"content_user": "content"}),
    ):
        await async_setup_auth(hass, app)
    await async_setup(hass, {})
    server = await aiohttp_server(app)
    coordinator.hass = hass
    coordinator.data = {"streams": {"door": {}}}
    coordinator.config_entry = entry
    coordinator._seen_events = deque(maxlen=512)
    listener = Mock()
    coordinator._event_listeners = {listener}
    event = {
        "id": 1,
        "stream_id": "door",
        "instance_id": "nvr",
        "labels": ["person"],
        "type": "ai_intrusion",
        "has_snapshot": True,
        "snapshot_url": "https://example.invalid/forged",
    }
    coordinator._accept_event(event)
    payload = hass.bus.async_fire.call_args.args[1]
    assert "authSig=" in payload["snapshot_url"]
    assert "authSig=" in payload["playback_url"]
    assert "snapshot_url" not in listener.call_args.args[0]
    assert "playback_url" not in listener.call_args.args[0]
    image, playback = (
        server.make_url(payload[k]) for k in ["snapshot_url", "playback_url"]
    )
    coordinator._accept_event(
        {**event, "id": 2, "has_snapshot": False, "type": "ai_detection"}
    )
    assert "snapshot_url" not in hass.bus.async_fire.call_args.args[1]
    assert "playback_url" in hass.bus.async_fire.call_args.args[1]
    async with ClientSession() as session:
        coordinator.client = NVRClient(
            session, str(nvr.make_url("")), "viewer", "private"
        )
        with patch(
            "homeassistant.helpers.network.get_url",
            return_value="http://example.invalid",
        ):
            async with session.get(image.with_query(None)) as r:
                assert r.status == 401
            async with session.get(str(image).replace("/1/", "/2/")) as r:
                assert r.status == 401
        async with session.get(image) as r:
            assert r.content_type == "image/jpeg"
            assert await r.read() == b"saved"
        async with session.get(playback) as r:
            assert r.status == 404
        ready = True
        async with session.get(playback, allow_redirects=False) as r:
            assert r.status == 302
            location = r.headers["Location"]
            assert location.startswith(
                "/api/lalmax_nvr/recordings/entry/door/clip?authSig="
            )
            assert location.endswith("#t=12.5")
            assert "private" not in location
        async with session.get(playback) as r:
            assert r.status == 200
            assert await r.read() == b"media"
        clip = "../bad"
        async with session.get(playback, allow_redirects=False) as r:
            assert r.status == 502
        revoked = True
        for url in (image, playback, server.make_url(location)):
            async with session.get(url) as r:
                assert r.status == 404
