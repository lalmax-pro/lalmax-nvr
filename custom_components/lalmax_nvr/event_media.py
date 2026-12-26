"""Resolve event evidence and seek into a completed recording at tap time."""

from datetime import timedelta
from math import isfinite
from urllib.parse import quote

from aiohttp import ClientError, ClientTimeout, web
from homeassistant.components.http import KEY_HASS, HomeAssistantView
from homeassistant.components.http.auth import async_sign_path

from .const import CATALOG_PATH
from .media_source import loaded_entry

_LINK_TTL = timedelta(hours=1)


def _safe_segment(value):
    return (
        isinstance(value, str)
        and value not in ("", ".", "..")
        and value.isprintable()
        and not any(ch in value for ch in "/\\?#%")
    )


def notification_urls(hass, event):
    """Sign only local paths, and only for NVR versions with event media."""
    if not isinstance(event.get("has_snapshot"), bool) or not _safe_segment(
        event["stream_id"]
    ):
        return {}
    base = f"/api/lalmax_nvr/events/{event['config_entry_id']}/{quote(event['stream_id'], safe='')}/{event['id']}"
    urls = {"playback_url": async_sign_path(hass, base + "/recording", _LINK_TTL)}
    if event["has_snapshot"]:
        urls["snapshot_url"] = async_sign_path(hass, base + "/snapshot", _LINK_TTL)
    return urls


class NVREventMediaView(HomeAssistantView):
    url = "/api/lalmax_nvr/events/{entry_id}/{stream_id}/{event_id}/{resource}"
    name = "api:lalmax_nvr:event_media"
    requires_auth = True

    async def get(self, request, entry_id, stream_id, event_id, resource):
        hass = request.app[KEY_HASS]
        entry = loaded_entry(hass, entry_id)
        if (
            entry is None
            or stream_id not in entry.runtime_data.data["streams"]
            or not _safe_segment(stream_id)
            or not event_id.isdecimal()
            or resource not in ("snapshot", "recording")
        ):
            raise web.HTTPNotFound
        client = entry.runtime_data.client
        sid = quote(stream_id, safe="")
        endpoint = (
            f"{client.url}/{CATALOG_PATH}/streams/{sid}/events/{event_id}/{resource}"
        )
        headers = {
            "Cache-Control": "private, no-store",
            "Referrer-Policy": "no-referrer",
        }
        try:
            async with client.session.get(
                endpoint,
                auth=client.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                if response.status == 404:
                    raise web.HTTPNotFound(
                        text="Event media unavailable. Retry after the recording is complete.",
                        headers=headers,
                    )
                if response.status != 200:
                    raise web.HTTPBadGateway
                if resource == "snapshot":
                    if response.content_type != "image/jpeg":
                        raise web.HTTPBadGateway
                    return web.Response(
                        body=await response.read(),
                        content_type="image/jpeg",
                        headers=headers,
                    )
                data = await response.json()
        except (ClientError, TimeoutError, ValueError) as err:
            raise web.HTTPBadGateway from err
        if not isinstance(data, dict) or not _safe_segment(data.get("recording_id")):
            raise web.HTTPBadGateway
        offset = data.get("offset_seconds")
        if type(offset) not in (int, float) or offset < 0 or not isfinite(offset):
            raise web.HTTPBadGateway
        path = f"/api/lalmax_nvr/recordings/{entry_id}/{sid}/{quote(data['recording_id'], safe='')}"
        target = async_sign_path(hass, path, _LINK_TTL)
        raise web.HTTPFound(location=f"{target}#t={offset}", headers=headers)
