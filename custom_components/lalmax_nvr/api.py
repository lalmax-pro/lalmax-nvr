"""Authenticated client for published NVR streams."""

import ipaddress
import json
import logging
from typing import NamedTuple
from urllib.parse import quote

from aiohttp import BasicAuth, ClientError, ClientSession, ClientTimeout
from yarl import URL

from .const import CATALOG_PATH


class EventCheckpoint(NamedTuple):
    """All publications for this event ID were delivered."""

    cursor: int


class CannotConnect(Exception):
    """The NVR cannot be reached or returned an invalid response."""


class InvalidAuth(Exception):
    """The NVR rejected the HTTP credentials."""


class PermissionDenied(Exception):
    """The account can read the NVR but cannot control devices."""


def normalize_url(raw: str) -> str:
    """Require an explicit HTTP(S) origin, optionally with a proxy path."""
    url = URL(raw.strip())
    if (
        url.scheme not in ("http", "https")
        or not url.host
        or url.user is not None
        or url.query_string
        or url.fragment
    ):
        raise ValueError("Expected an HTTP(S) URL without credentials or query")
    return str(url).rstrip("/")


class NVRClient:
    """Never forward HTTP account credentials to RTSP or arbitrary media URLs."""

    def __init__(
        self, session: ClientSession, url: str, username: str, password: str
    ) -> None:
        self.session = session
        self.url = normalize_url(url)
        self.auth = BasicAuth(username, password)

    async def catalog(self) -> dict:
        """Fetch all published streams in a single stable catalog."""
        try:
            async with self.session.get(
                f"{self.url}/{CATALOG_PATH}",
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                if response.status in (401, 403):
                    raise InvalidAuth
                if response.status != 200:
                    raise CannotConnect(f"NVR HTTP status {response.status}")
                data = await response.json()
            if (
                not isinstance(data, dict)
                or not isinstance(data.get("instance_id"), str)
                or not data["instance_id"]
                or not isinstance(data.get("enabled"), bool)
                or not isinstance(data.get("streams"), list)
            ):
                raise CannotConnect("Invalid NVR catalog")
            streams = {}
            for stream in data["streams"]:
                if (
                    not isinstance(stream, dict)
                    or not isinstance(stream.get("stream_id"), str)
                    or not stream["stream_id"]
                    or not isinstance(stream.get("active"), bool)
                    or not isinstance(stream.get("rtsp_url"), str)
                ):
                    raise CannotConnect("Invalid NVR stream")
                media_url = URL(stream["rtsp_url"])
                if not stream["rtsp_url"]:
                    streams[stream["stream_id"]] = dict(stream, active=False)
                    continue
                if media_url.scheme != "rtsp" or not media_url.host:
                    raise CannotConnect("Invalid NVR playback URL")
                stream = dict(stream)
                # Embedded installations commonly advertise loopback by default.
                try:
                    local = ipaddress.ip_address(media_url.host)
                    replace_host = local.is_loopback or local.is_unspecified
                except ValueError:
                    replace_host = media_url.host == "localhost"
                if replace_host:
                    media_url = media_url.with_host(URL(self.url).host)
                stream["rtsp_url"] = str(media_url.with_user(None))
                streams[stream["stream_id"]] = stream
            data["streams"] = streams if data["enabled"] else {}
            return data
        except (ClientError, TimeoutError, ValueError, TypeError, KeyError) as err:
            raise CannotConnect("Unable to read NVR catalog") from err

    async def snapshot(self, stream_id: str) -> bytes | None:
        """Fetch only the authenticated NVR snapshot endpoint."""
        try:
            async with self.session.get(
                f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/snapshot",
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                if response.status != 200:
                    return None
                if not response.headers.get("Content-Type", "").startswith("image/"):
                    return None
                return await response.read()
        except (TimeoutError, ClientError):
            return None

    def recording_url(self, stream_id: str, recording_id: str = "") -> str:
        """Build only our scoped NVR recording endpoints."""
        base = (
            f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/recordings"
        )
        return f"{base}/{quote(recording_id, safe='')}" if recording_id else base

    async def recording_json(self, stream_id: str, recording_id: str = "", offset=0):
        """Recheck publication and recording ownership on the NVR for each read."""
        return await self._media_json(
            self.recording_url(stream_id, recording_id),
            {"offset": offset, "limit": 100} if not recording_id else None,
        )

    async def timeline(self, stream_id, kind, start, end, offset):
        return await self._media_json(
            f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/timeline",
            {"kind": kind, "start": start, "end": end, "offset": offset, "limit": 100},
        )

    async def event_recording(self, stream_id, event_id: int):
        return await self._media_json(
            f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/events/{event_id}/recording"
        )

    async def _media_json(self, url, params=None):
        try:
            async with self.session.get(
                url,
                params=params,
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                if response.status in (401, 403):
                    raise InvalidAuth
                if response.status != 200:
                    raise CannotConnect(
                        "Recording is unavailable or no longer published"
                    )
                result = await response.json()
                if not isinstance(result, dict):
                    raise CannotConnect("Invalid recording response")
                return result
        except (ClientError, TimeoutError, ValueError) as err:
            raise CannotConnect("Unable to read NVR recordings") from err

    async def ptz(self, stream_id: str, command=None):
        """Control only the camera currently bound to a published stream."""
        endpoint = f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/ptz"
        try:
            async with self.session.request(
                "POST" if command is not None else "GET",
                endpoint if command is not None else endpoint + "/presets",
                json=command,
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=45),
            ) as response:
                if response.status == 401:
                    raise InvalidAuth
                if response.status == 403:
                    raise PermissionDenied
                if response.status != 200:
                    raise CannotConnect("PTZ command, binding or device is unavailable")
                return await response.json()
        except (ClientError, TimeoutError, ValueError) as err:
            raise CannotConnect("PTZ request failed") from err

    async def create_webrtc(self, stream_id, offer):
        """Negotiate only through NVR; never send account secrets to peer URLs."""
        endpoint = (
            f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/webrtc"
        )
        try:
            async with self.session.post(
                endpoint,
                data=offer,
                headers={"Content-Type": "application/sdp"},
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=25),
            ) as response:
                if response.status == 401:
                    raise InvalidAuth
                if response.status != 201:
                    raise CannotConnect("NVR rejected the WebRTC offer")
                # Only use the signed opaque token, never request Location itself.
                token = URL(response.headers.get("Location", "")).path.rsplit("/", 1)[
                    -1
                ]
                if (
                    not token
                    or len(token) > 8192
                    or any(
                        ch
                        not in "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-."
                        for ch in token
                    )
                ):
                    raise CannotConnect("Invalid NVR session token")
                try:
                    answer = bytearray()
                    async for chunk in response.content.iter_chunked(16384):
                        answer.extend(chunk)
                        if len(answer) > 262144:
                            raise CannotConnect("Invalid SDP answer")
                    if not answer.startswith(b"v=0"):
                        raise CannotConnect("Invalid SDP answer")
                    return answer.decode("utf-8"), token
                except BaseException:
                    await self.close_webrtc(stream_id, token)
                    raise
        except (ClientError, TimeoutError, ValueError) as err:
            raise CannotConnect("Unable to negotiate WebRTC") from err

    async def close_webrtc(self, stream_id, token):
        """Cleanup is idempotent, including after publication withdrawal."""
        endpoint = f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/webrtc/{quote(token, safe='')}"
        try:
            async with self.session.delete(
                endpoint,
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                return response.status in (200, 204, 400, 404)
        except (ClientError, TimeoutError):
            return False

    async def events(self, instance_id=None, cursor=None):
        """Read the publication-scoped live feed; None marks a connection."""
        try:
            async with self.session.get(
                f"{self.url}/{CATALOG_PATH}/events",
                params={"resume": instance_id} if instance_id else None,
                headers={"Last-Event-ID": str(cursor)} if cursor is not None else None,
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=None, sock_connect=15, sock_read=45),
            ) as response:
                if response.status in (401, 403):
                    raise InvalidAuth
                if response.status != 200 or not response.headers.get(
                    "Content-Type", ""
                ).startswith("text/event-stream"):
                    raise CannotConnect("NVR event feed unavailable")
                yield None
                data = []
                checkpoint = None
                event_type = ""
                async for raw in response.content:
                    line = raw.decode("utf-8").rstrip("\r\n")
                    if not line:
                        if event_type == "gap":
                            logging.getLogger(__name__).warning(
                                "NVR event history is incomplete. Check the NVR timeline for missed events"
                            )
                        elif data:
                            try:
                                event = json.loads("\n".join(data))
                            except (ValueError, TypeError):
                                event = None
                            if isinstance(event, dict):
                                yield event
                        elif checkpoint is not None:
                            yield EventCheckpoint(checkpoint)
                        data = []
                        checkpoint = None
                        event_type = ""
                    elif line.startswith("id:"):
                        value = line[3:].strip()
                        if (
                            value.isdecimal()
                            and len(value) <= 19
                            and int(value) < 2**63
                        ):
                            checkpoint = int(value)
                    elif line.startswith("event:"):
                        event_type = line[6:].strip()
                    elif line.startswith("data:"):
                        data.append(line[5:].lstrip(" "))
                        if sum(map(len, data)) > 65536:
                            raise CannotConnect("NVR event exceeds maximum size")
        except (ClientError, TimeoutError, ValueError) as err:
            raise CannotConnect("NVR event connection interrupted") from err

    async def recording(self, stream_id: str, command: str) -> None:
        """Request recording or change the existing plan for one publication."""
        endpoint = (
            f"{self.url}/{CATALOG_PATH}/streams/{quote(stream_id, safe='')}/recording"
        )
        body = {"command": command}
        try:
            async with self.session.post(
                endpoint,
                json=body,
                auth=self.auth,
                allow_redirects=False,
                timeout=ClientTimeout(total=15),
            ) as response:
                if response.status == 401:
                    raise InvalidAuth
                if response.status == 403:
                    raise PermissionDenied
                if response.status == 404:
                    raise CannotConnect(
                        "NVR recording action, publication or plan not found"
                    )
                if response.status == 409:
                    raise CannotConnect(
                        "NVR recording is paused or unsupported for this stream"
                    )
                if response.status != 200 or await response.json() != body:
                    raise CannotConnect("NVR recording action unavailable")
        except (ClientError, TimeoutError, ValueError) as err:
            raise CannotConnect("NVR recording request failed") from err
