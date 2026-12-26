"""Browse NVR recordings and proxy authenticated, seekable MP4 playback."""

from datetime import date, datetime, time, timedelta
from math import isfinite
from urllib.parse import quote, unquote

from aiohttp import ClientError, ClientTimeout, web
from homeassistant.components.http import KEY_HASS, HomeAssistantView
from homeassistant.components.http.auth import async_sign_path
from homeassistant.components.media_player import BrowseError, MediaClass, MediaType
from homeassistant.components.media_source import (
    BrowseMediaSource,
    MediaSource,
    PlayMedia,
    Unresolvable,
)
from homeassistant.util import dt as dt_util

from .api import CannotConnect, InvalidAuth
from .const import DOMAIN

_MEDIA_ERRORS = (
    CannotConnect,
    InvalidAuth,
    KeyError,
    TypeError,
    ValueError,
    OverflowError,
    OSError,
)


class NVRMediaError(BrowseError, Unresolvable):
    """Report the same scoped-resource error in browsing and resolution."""


def safe_segment(value):
    return (
        isinstance(value, str)
        and value not in ("", ".", "..")
        and value.isprintable()
        and not any(ch in value for ch in "/\\?#%")
    )


def event_target(data):
    if not isinstance(data, dict) or not safe_segment(data.get("recording_id")):
        raise ValueError
    offset = data.get("offset_seconds")
    if type(offset) not in (int, float) or offset < 0 or not isfinite(offset):
        raise ValueError
    return data["recording_id"], offset


def loaded_entry(hass, entry_id):
    """Never resolve an unloaded entry or another integration's entry."""
    return next(
        (
            e
            for e in hass.config_entries.async_loaded_entries(DOMAIN)
            if e.entry_id == entry_id
        ),
        None,
    )


def folder(identifier, title, children):
    return BrowseMediaSource(
        domain=DOMAIN,
        identifier=identifier,
        title=title,
        media_class=MediaClass.DIRECTORY,
        media_content_type=MediaType.VIDEO,
        can_play=False,
        can_expand=True,
        children=children,
    )


def video(identifier, title):
    return BrowseMediaSource(
        domain=DOMAIN,
        identifier=identifier,
        title=title,
        media_class=MediaClass.VIDEO,
        media_content_type="video/mp4",
        can_play=True,
        can_expand=False,
    )


def calendar_folders(prefix, kind, value):
    day = date.fromisoformat(value)
    if kind == "days":
        days = [day - timedelta(days=i) for i in range(31)]
        return [folder(f"{prefix}/day/{d}", d.isoformat(), []) for d in days[:-1]] + [
            folder(f"{prefix}/days/{days[-1]}", "Earlier dates", [])
        ]

    # Build hours on the UTC clock so both occurrences of a repeated local hour survive.
    zone = dt_util.get_default_time_zone()
    midnight = datetime.combine(day, time.min, zone)
    start, end = (
        int(midnight.timestamp()),
        int((midnight + timedelta(days=1)).timestamp()),
    )
    children = [folder(f"{prefix}/events/{start},{end},0", "Events", [])]
    for hour in range(start, end, 3600):
        title = datetime.fromtimestamp(hour, zone).strftime("%H:%M %z")
        children.append(
            folder(f"{prefix}/recordings/{hour},{min(hour + 3600, end)},0", title, [])
        )
    return children


def timeline_items(prefix, kind, rows, start, end):
    zone = dt_util.get_default_time_zone()
    if kind == "recordings":
        children = [folder(f"{prefix}/events/{start},{end},0", "Events", [])]
    else:
        children = []
    for row in rows:
        at = datetime.fromisoformat(row["started_at"]).astimezone(zone)
        if kind == "events":
            title = f"{at:%H:%M:%S %z} · {row['type']} · {', '.join(row['labels'])}"
            children.append(video(f"{prefix}/event/{row['id']}", title))
        else:
            title = f"{at:%Y-%m-%d %H:%M:%S %z} · {row['duration']:.0f}s"
            clip = quote(row["id"], safe="")
            children.append(video(f"{prefix}/seek/{start},{clip}", title))
    return children


async def async_get_media_source(hass):
    return NVRMediaSource(hass)


class NVRMediaSource(MediaSource):
    name = "lalmax-nvr recordings"

    def __init__(self, hass):
        super().__init__(DOMAIN)
        self.hass = hass

    def parse(self, identifier):
        parts = identifier.split("/") if identifier else []
        if not parts:
            return None, None, None, None
        entry = loaded_entry(self.hass, parts[0])
        if entry is None:
            raise NVRMediaError("NVR integration is not loaded")
        if len(parts) == 1:
            return entry, None, None, None
        sid = unquote(parts[1])
        if not safe_segment(sid) or sid not in entry.runtime_data.data["streams"]:
            raise NVRMediaError("Stream is no longer published")
        if len(parts) == 2:
            return entry, sid, "page", "0"
        if len(parts) != 4 or parts[2] not in (
            "page",
            "clip",
            "days",
            "day",
            "recordings",
            "events",
            "event",
            "seek",
        ):
            raise NVRMediaError("Invalid recording identifier")
        return entry, sid, parts[2], unquote(parts[3])

    async def async_browse_media(self, item):
        entry, sid, kind, value = self.parse(item.identifier)
        if entry is None:
            return folder(
                "",
                self.name,
                [
                    folder(e.entry_id, e.title, [])
                    for e in self.hass.config_entries.async_loaded_entries(DOMAIN)
                ],
            )
        if sid is None:
            return folder(
                entry.entry_id,
                entry.title,
                [
                    folder(
                        f"{entry.entry_id}/{quote(s, safe='')}",
                        data.get("name") or s,
                        [],
                    )
                    for s, data in entry.runtime_data.data["streams"].items()
                ],
            )
        prefix = f"{entry.entry_id}/{quote(sid, safe='')}"
        client = entry.runtime_data.client
        try:
            if kind in ("days", "day"):
                return folder(
                    item.identifier,
                    "Timeline" if kind == "days" else value,
                    calendar_folders(prefix, kind, value),
                )
            if kind in ("recordings", "events"):
                start, end, offset = map(int, value.split(","))
                if (
                    start < 0
                    or not 0 < end - start <= 26 * 3600
                    or not 0 <= offset <= 1000000
                ):
                    raise ValueError
                data = await client.timeline(sid, kind, start, end, offset)
                if not isinstance(data[kind], list) or type(data["total"]) is not int:
                    raise ValueError
                children = timeline_items(prefix, kind, data[kind], start, end)
                page = f"{prefix}/{kind}/{start},{end},"
                title = datetime.fromtimestamp(
                    start, dt_util.get_default_time_zone()
                ).strftime("%Y-%m-%d %H:%M %z")
            elif kind == "page" and value.isdecimal() and int(value) <= 1000000:
                offset = int(value)
                data = await client.recording_json(sid, offset=offset)
                if (
                    not isinstance(data["recordings"], list)
                    or type(data["total"]) is not int
                ):
                    raise ValueError
                children = []
                if not offset and data.get("timeline_available"):
                    children.append(
                        folder(f"{prefix}/days/{dt_util.now().date()}", "Timeline", [])
                    )
                children.extend(
                    video(
                        f"{prefix}/clip/{quote(rec['id'], safe='')}",
                        f"{rec['started_at']} · {rec['duration']:.0f}s",
                    )
                    for rec in data["recordings"]
                )
                page = f"{prefix}/page/"
                title = entry.runtime_data.data["streams"][sid].get("name") or sid
            else:
                raise ValueError
            if offset + 100 < data["total"]:
                children.append(
                    folder(
                        f"{page}{offset + 100}",
                        f"Next 100 {kind if kind == 'events' else 'recordings'}",
                        [],
                    )
                )
            return folder(item.identifier, title, children)
        except _MEDIA_ERRORS as err:
            raise NVRMediaError("Unable to browse NVR recordings") from err

    async def async_resolve_media(self, item):
        entry, sid, kind, value = self.parse(item.identifier)
        if not entry or not sid or kind not in ("clip", "seek", "event") or not value:
            raise NVRMediaError("Choose a recording to play")
        client = entry.runtime_data.client
        offset = 0
        try:
            if kind == "event":
                if not value.isdecimal() or int(value) <= 0:
                    raise ValueError
                data = await client.event_recording(sid, int(value))
                value, offset = event_target(data)
            else:
                if kind == "seek":
                    hour, value = value.split(",", 1)
                    if not hour.isdecimal():
                        raise ValueError
                if not safe_segment(value):
                    raise ValueError
                rec = await client.recording_json(sid, value)
                if kind == "seek":
                    offset = max(
                        0,
                        int(hour)
                        - datetime.fromisoformat(rec["started_at"]).timestamp(),
                    )
                    if offset >= rec["duration"] and offset > 0:
                        raise ValueError
        except _MEDIA_ERRORS as err:
            raise NVRMediaError("Recording is unavailable") from err
        path = "/api/lalmax_nvr/recordings/" + "/".join(
            quote(s, safe="") for s in (entry.entry_id, sid, value)
        )
        url = async_sign_path(self.hass, path, timedelta(hours=1))
        if offset:
            url += f"#t={offset:g}"
        return PlayMedia(url, "video/mp4")


class NVRRecordingView(HomeAssistantView):
    """Stream bytes with bounded memory; signed HA URLs contain no NVR secrets."""

    url = "/api/lalmax_nvr/recordings/{entry_id}/{stream_id}/{recording_id}"
    name = "api:lalmax_nvr:recordings"
    requires_auth = True

    async def get(self, request, entry_id, stream_id, recording_id):
        return await self._proxy(request, entry_id, stream_id, recording_id)

    async def head(self, request, entry_id, stream_id, recording_id):
        return await self._proxy(request, entry_id, stream_id, recording_id)

    async def _proxy(self, request, entry_id, stream_id, recording_id):
        entry = loaded_entry(request.app[KEY_HASS], entry_id)
        if (
            entry is None
            or not safe_segment(stream_id)
            or not safe_segment(recording_id)
            or stream_id not in entry.runtime_data.data["streams"]
        ):
            raise web.HTTPNotFound
        client = entry.runtime_data.client
        headers = {"Accept-Encoding": "identity"}
        headers.update(
            {
                key: request.headers[key]
                for key in ("Range", "If-Range")
                if key in request.headers
            }
        )
        try:
            async with client.session.request(
                request.method,
                client.recording_url(stream_id, recording_id) + "/file",
                auth=client.auth,
                headers=headers,
                allow_redirects=False,
                timeout=ClientTimeout(total=None, sock_connect=15, sock_read=30),
            ) as upstream:
                if upstream.status not in (200, 206, 304, 416):
                    if upstream.status == 404:
                        raise web.HTTPNotFound
                    raise web.HTTPBadGateway
                forwarded = {
                    key: upstream.headers[key]
                    for key in (
                        "Content-Length",
                        "Content-Range",
                        "Accept-Ranges",
                        "ETag",
                        "Last-Modified",
                    )
                    if key in upstream.headers
                }
                forwarded.update(
                    {"Content-Type": "video/mp4", "Cache-Control": "no-store"}
                )
                response = web.StreamResponse(status=upstream.status, headers=forwarded)
                await response.prepare(request)
                if request.method != "HEAD":
                    async for chunk in upstream.content.iter_chunked(65536):
                        await response.write(chunk)
                await response.write_eof()
                return response
        except (ClientError, TimeoutError) as err:
            raise web.HTTPBadGateway from err
