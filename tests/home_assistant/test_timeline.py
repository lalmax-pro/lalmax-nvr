"""HA calendar days, overlap seeking and event playback."""

from datetime import UTC, datetime
from types import SimpleNamespace
from unittest.mock import patch
from zoneinfo import ZoneInfo

import pytest
from aiohttp import ClientSession, web
from homeassistant.components.media_source import MediaSourceError

from custom_components.lalmax_nvr.api import NVRClient
from custom_components.lalmax_nvr.media_source import NVRMediaSource


@pytest.mark.asyncio
async def test_timeline(aiohttp_server):
    root = "/api/integrations/home-assistant/streams/published"
    rec = {"id": "clip", "started_at": "2026-11-01T05:57:00Z", "duration": 360}

    async def upstream(request):
        assert request.headers["Authorization"].startswith("Basic ")
        if request.path == root + "/recordings":
            return web.json_response(
                {"timeline_available": True, "recordings": [rec], "total": 1}
            )
        if request.path == root + "/recordings/clip":
            return web.json_response(rec)
        if request.path == root + "/events/42/recording":
            return web.json_response({"recording_id": "clip", "offset_seconds": 182.5})
        if request.path == root + "/events/43/recording":
            raise web.HTTPNotFound
        assert request.path == root + "/timeline"
        assert int(request.query["start"]) == int(
            datetime(2026, 11, 1, 6, tzinfo=UTC).timestamp()
        )
        assert int(request.query["end"]) - int(request.query["start"]) == 3600
        if request.query["kind"] == "events":
            if request.query["offset"] == "100":
                return web.json_response({"events": [], "total": 101})
            return web.json_response(
                {
                    "events": [
                        {
                            "type": "ai_detection",
                            "started_at": "2026-11-01T06:00:12.5Z",
                            "id": 42,
                            "labels": ["person"],
                        }
                    ],
                    "total": 101,
                }
            )
        return web.json_response({"recordings": [rec], "total": 1})

    app = web.Application()
    app.router.add_get(root + "/{path:.*}", upstream)
    server = await aiohttp_server(app)
    async with ClientSession() as session:
        client = NVRClient(session, str(server.make_url("")), "admin", "secret")
        entry = SimpleNamespace(
            entry_id="entry",
            runtime_data=SimpleNamespace(
                data={"streams": {"published": {}}}, client=client
            ),
        )
        hass = SimpleNamespace(
            config_entries=SimpleNamespace(async_loaded_entries=lambda domain: [entry])
        )
        source = NVRMediaSource(hass)
        sid = "entry/published"

        async def browse(identifier):
            return (
                await source.async_browse_media(SimpleNamespace(identifier=identifier))
            ).children

        zone = ZoneInfo("America/New_York")
        with (
            patch(
                "custom_components.lalmax_nvr.media_source.dt_util.now",
                return_value=datetime(2026, 11, 1, 10, tzinfo=zone),
            ),
            patch(
                "custom_components.lalmax_nvr.media_source.dt_util.get_default_time_zone",
                return_value=zone,
            ),
            patch(
                "custom_components.lalmax_nvr.media_source.async_sign_path",
                lambda hass, path, duration: path + "?authSig=test",
            ),
        ):
            main = await browse(sid)
            days = await browse(main[0].identifier)
            assert days[0].title == "2026-11-01"
            assert (await browse(days[-1].identifier))[0].title < days[-2].title
            hours = await browse(days[0].identifier)
            assert len(hours) == 26
            assert hours[2].title != hours[3].title
            clips = await browse(hours[3].identifier)
            assert clips[1].can_play
            playback = await source.async_resolve_media(clips[1])
            assert playback.url.endswith("/clip?authSig=test#t=180")
            events = await browse(clips[0].identifier)
            assert "person" in events[0].title
            assert await browse(events[-1].identifier) == []
            playback = await source.async_resolve_media(events[0])
            assert playback.url.endswith("/clip?authSig=test#t=182.5")
            for bad in ("event/43", "seek/0,..", "seek/1,", "event/not-a-number"):
                with pytest.raises(MediaSourceError):
                    await source.async_resolve_media(
                        SimpleNamespace(identifier=f"{sid}/{bad}")
                    )
            for bad in (
                "day/bad",
                "recordings/4,2,0",
                "events/0,3600,-2",
                "events/0,999999,0",
            ):
                with pytest.raises(MediaSourceError):
                    await browse(f"{sid}/{bad}")
