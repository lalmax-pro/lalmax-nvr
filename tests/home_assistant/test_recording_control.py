"""Exercise the recording action through the camera and authenticated NVR client."""

from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from aiohttp import BasicAuth, ClientSession, web
from homeassistant.exceptions import HomeAssistantError

from custom_components.lalmax_nvr.api import NVRClient
from custom_components.lalmax_nvr.camera import NVRCamera


@pytest.mark.asyncio
async def test_recording_commands(aiohttp_server):
    received = []

    async def control(request):
        assert BasicAuth.decode(request.headers["Authorization"]) == BasicAuth(
            "admin", "secret"
        )
        body = await request.json()
        received.append(body)
        return web.json_response(body)

    app = web.Application()
    app.router.add_post(
        "/api/integrations/home-assistant/streams/main/recording", control
    )
    server = await aiohttp_server(app)
    async with ClientSession() as session:
        coordinator = SimpleNamespace(
            client=NVRClient(session, str(server.make_url("")), "admin", "secret"),
            data={"streams": {"main": {"active": True}}},
            async_request_refresh=AsyncMock(),
        )
        camera = SimpleNamespace(coordinator=coordinator, stream_id="main")
        commands = ["start", "stop", "enable_plan", "disable_plan"]
        for command in commands:
            await NVRCamera.async_recording(camera, command)
        assert received == [{"command": command} for command in commands]
        assert coordinator.async_request_refresh.await_count == len(commands)
        coordinator.data["streams"].clear()
        with pytest.raises(HomeAssistantError, match="published"):
            await NVRCamera.async_recording(camera, "start")
        assert len(received) == len(commands)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("status", "reason"),
    [
        (401, "credentials"),
        (403, "permission"),
        (404, "plan"),
        (409, "paused"),
        (302, "unavailable"),
    ],
)
async def test_recording_errors(aiohttp_server, status, reason):
    async def control(request):
        return web.Response(status=status, headers={"Location": "/other"})

    app = web.Application()
    app.router.add_post(
        "/api/integrations/home-assistant/streams/main/recording", control
    )
    server = await aiohttp_server(app)
    async with ClientSession() as session:
        coordinator = SimpleNamespace(
            client=NVRClient(session, str(server.make_url("")), "viewer", "secret"),
            data={"streams": {"main": {"active": True}}},
        )
        camera = SimpleNamespace(coordinator=coordinator, stream_id="main")
        with pytest.raises(HomeAssistantError, match=reason):
            await NVRCamera.async_recording(camera, "enable_plan")
