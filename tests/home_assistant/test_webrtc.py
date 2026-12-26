"""Scope and lifecycle checks for the optional WebRTC provider."""

import asyncio
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from aiohttp import ClientSession, web
from homeassistant.components.camera.webrtc import WebRTCClientConfiguration
from webrtc_models import RTCIceCandidateInit, RTCIceServer

from custom_components.lalmax_nvr.api import CannotConnect, NVRClient
from custom_components.lalmax_nvr.webrtc import NVRWebRTCProvider

OFFER = (
    "v=0\r\na=group:BUNDLE a v\r\n"
    "m=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=mid:a\r\n"
    "m=video 9 UDP/TLS/RTP/SAVPF 102\r\na=mid:v\r\n"
)
RELAY = "candidate:1 1 udp 1677734910 192.0.2.1 49160 typ relay raddr 0.0.0.0 rport 0"


def make_provider(urls):
    client = SimpleNamespace(
        create_webrtc=AsyncMock(return_value=("v=0", "signed-token")),
        close_webrtc=AsyncMock(return_value=True),
    )
    coordinator = SimpleNamespace(
        config_entry=SimpleNamespace(data={"low_latency": True}),
        data={
            "streams": {
                "main": {
                    "rtsp_url": "rtsp://nvr/live/main?token=media",
                    "active": True,
                    "webrtc_supported": True,
                }
            }
        },
        client=client,
        hass=SimpleNamespace(async_create_task=asyncio.create_task),
    )
    provider = NVRWebRTCProvider(coordinator)
    source = "rtsp://viewer:secret@nvr/live/main?token=media"
    config = WebRTCClientConfiguration()
    config.configuration.ice_servers.append(RTCIceServer(urls=urls))
    camera = SimpleNamespace(
        entity_id="camera.main",
        stream_source=AsyncMock(return_value=source),
        async_get_webrtc_client_configuration=lambda: config,
    )
    return provider, camera, client


@pytest.mark.asyncio
async def test_provider_includes_trickled_relay_in_single_whep_offer():
    provider, camera, client = make_provider(["stun:example.org", "turn:example.org"])
    messages = []
    task = asyncio.create_task(
        provider.async_handle_async_webrtc_offer(camera, OFFER, "play", messages.append)
    )
    await asyncio.sleep(0)
    await provider.async_on_webrtc_candidate(
        "other", RTCIceCandidateInit(RELAY.replace("49160", "49161"))
    )
    for ignored in (
        RTCIceCandidateInit(RELAY.replace("typ relay", "typ host")),
        RTCIceCandidateInit(RELAY.replace("1677734910", "invalid")),
        RTCIceCandidateInit(RELAY.replace("49160", "65536")),
        RTCIceCandidateInit(RELAY.replace("192.0.2.1", "invalid")),
        RTCIceCandidateInit(RELAY + "\r\na=inactive"),
        RTCIceCandidateInit(RELAY, sdp_mid="a", sdp_m_line_index=1),
        RTCIceCandidateInit(RELAY, sdp_mid="unknown"),
    ):
        await provider.async_on_webrtc_candidate("play", ignored)
    client.create_webrtc.assert_not_awaited()
    await provider.async_on_webrtc_candidate(
        "play", RTCIceCandidateInit(RELAY, sdp_mid="a", sdp_m_line_index=0)
    )
    await provider.async_on_webrtc_candidate(
        "play", RTCIceCandidateInit(RELAY, sdp_m_line_index=1)
    )
    await task
    expected = OFFER.replace("m=video", f"a={RELAY}\r\nm=video")
    client.create_webrtc.assert_awaited_once_with("main", expected)
    assert messages[0].answer == "v=0"
    await provider.async_shutdown()


@pytest.mark.asyncio
@pytest.mark.parametrize("stop", ["close", "unregister", "shutdown"])
async def test_stop_while_gathering_relay_does_not_start_whep(stop):
    provider, camera, client = make_provider("turns:example.org")
    messages = []
    task = asyncio.create_task(
        provider.async_handle_async_webrtc_offer(camera, OFFER, "play", messages.append)
    )
    await asyncio.sleep(0)
    if stop == "close":
        provider.async_close_session("play")
    elif stop == "unregister":
        await provider.async_unregister_camera(camera)
    else:
        await provider.async_shutdown()
    await provider.async_on_webrtc_candidate("play", RTCIceCandidateInit(RELAY))
    await asyncio.wait_for(task, 0.5)
    client.create_webrtc.assert_not_awaited()
    assert not messages and not provider.pending


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("urls", "offer"),
    [
        ("stun:example.org", OFFER),
        ("turn:example.org", OFFER + f"a={RELAY}\r\n"),
        ("turn:example.org", OFFER + "a=end-of-candidates\r\n"),
    ],
)
async def test_provider_skips_wait_if_no_more_relays_expected(urls, offer):
    provider, camera, client = make_provider(urls)
    messages = []
    async with asyncio.timeout(0.5):
        await provider.async_handle_async_webrtc_offer(
            camera, offer, "play", messages.append
        )
    client.create_webrtc.assert_awaited_once_with("main", offer)
    await provider.async_shutdown()


@pytest.mark.asyncio
async def test_provider_relay_timeout_keeps_original_offer(monkeypatch):
    monkeypatch.setattr("custom_components.lalmax_nvr.webrtc._RELAY_WAIT_SECONDS", 0)
    provider, camera, client = make_provider("turn:example.org")
    messages = []
    await provider.async_handle_async_webrtc_offer(
        camera, OFFER, "play", messages.append
    )
    client.create_webrtc.assert_awaited_once_with("main", OFFER)
    assert messages[0].answer == "v=0"
    await provider.async_shutdown()


@pytest.mark.asyncio
async def test_provider_pending_close_shutdown_and_source_scope():
    ready, release = asyncio.Event(), asyncio.Event()

    async def negotiate(*args):
        ready.set()
        await release.wait()
        return "v=0", "signed-token"

    provider, camera, client = make_provider(["stun:example.org"])
    client.create_webrtc = negotiate
    source = await camera.stream_source()
    assert provider.async_is_supported(source)
    assert not provider.async_is_supported("rtsp://other/live/main?token=media")
    assert not provider.async_is_supported("invalid")
    messages = []
    task = asyncio.create_task(
        provider.async_handle_async_webrtc_offer(
            camera, "offer", "pending", messages.append
        )
    )
    await ready.wait()
    provider.async_close_session("pending")
    release.set()
    await task
    assert not messages and not provider.sessions
    client.close_webrtc.assert_awaited_once_with("main", "signed-token")
    await provider.async_handle_async_webrtc_offer(
        camera, "offer", "active", messages.append
    )
    assert len(messages) == 1 and "active" in provider.sessions
    await provider.async_unregister_camera(camera)
    await provider.async_shutdown()
    assert not provider.sessions and not provider.close_tasks
    assert client.close_webrtc.await_count == 2
    assert not provider.async_is_supported(source)


@pytest.mark.asyncio
async def test_client_chunked_answer_and_no_location_follow(aiohttp_server):
    closed = []
    mode = "valid"

    async def negotiate(request):
        if mode == "redirect":
            raise web.HTTPTemporaryRedirect("http://untrusted.invalid/secret")
        answer = web.StreamResponse(
            status=201,
            headers={"Location": "https://untrusted.invalid/session/signed-token"},
        )
        await answer.prepare(request)
        await answer.write(b"v=0\r\n")
        await asyncio.sleep(0.01)
        await answer.write(b"a=test\r\n" if mode == "valid" else b"x" * 262144)
        await answer.write_eof()
        return answer

    async def cleanup(request):
        closed.append(request.match_info["token"])
        return web.Response(status=204)

    app = web.Application()
    app.router.add_post(
        "/api/integrations/home-assistant/streams/main/webrtc", negotiate
    )
    app.router.add_delete(
        "/api/integrations/home-assistant/streams/main/webrtc/{token}", cleanup
    )
    server = await aiohttp_server(app)
    async with ClientSession() as session:
        client = NVRClient(session, str(server.make_url("")), "viewer", "secret")
        answer, token = await client.create_webrtc("main", "offer")
        assert answer == "v=0\r\na=test\r\n" and token == "signed-token"
        assert await client.close_webrtc("main", token)
        mode = "large"
        with pytest.raises(CannotConnect):
            await client.create_webrtc("main", "offer")
        assert closed == ["signed-token", "signed-token"]
        mode = "redirect"
        with pytest.raises(CannotConnect):
            await client.create_webrtc("main", "offer")
