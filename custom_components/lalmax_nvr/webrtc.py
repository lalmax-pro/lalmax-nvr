"""Optional WHEP provider retaining HA's HLS playback path."""

import asyncio
from dataclasses import dataclass, field
from ipaddress import ip_address

from homeassistant.components.camera.webrtc import (
    CameraWebRTCProvider,
    WebRTCAnswer,
    WebRTCError,
)
from homeassistant.core import callback
from webrtc_models import RTCIceCandidateInit
from yarl import URL

from .api import CannotConnect, InvalidAuth
from .const import CONF_LOW_LATENCY, DOMAIN

_RELAY_WAIT_SECONDS = 2


def _needs_relay(camera, offer: str) -> bool:
    if "a=end-of-candidates" in offer or " typ relay" in offer:
        return False
    config = camera.async_get_webrtc_client_configuration().configuration
    return any(
        url.lower().startswith(("turn:", "turns:"))
        for server in config.ice_servers
        for url in ([server.urls] if isinstance(server.urls, str) else server.urls)
    )


@dataclass
class _PendingOffer:
    entity_id: str
    sdp: str
    ready: asyncio.Event = field(default_factory=asyncio.Event)

    def add_relay(self, candidate: RTCIceCandidateInit) -> None:
        """Fold a single trickled relay into the corresponding SDP media section."""
        value = candidate.candidate
        if self.ready.is_set() or not value:
            return
        if len(value) > 2048 or not value.isascii() or not value.isprintable():
            return
        parts = value.split()
        if (
            len(parts) < 8
            or not value.startswith("candidate:")
            or parts[1] != "1"
            or parts[2].lower() != "udp"
            or not parts[3].isdigit()
            or not 0 < int(parts[3]) < 2**32
            or not parts[5].isdigit()
            or not 0 < int(parts[5]) <= 65535
            or parts[6:8] != ["typ", "relay"]
        ):
            return
        try:
            ip_address(parts[4])
        except ValueError:
            return

        lines = self.sdp.splitlines()
        media = [i for i, line in enumerate(lines) if line.startswith("m=")]
        for index, start in enumerate(media):
            end = media[index + 1] if index + 1 < len(media) else len(lines)
            if candidate.sdp_m_line_index not in (None, index):
                continue
            if candidate.sdp_mid is not None and (
                f"a=mid:{candidate.sdp_mid}" not in lines[start:end]
            ):
                continue
            lines.insert(end, f"a={value}")
            self.sdp = "\r\n".join(lines) + "\r\n"
            self.ready.set()
            return


class NVRWebRTCProvider(CameraWebRTCProvider):
    def __init__(self, coordinator):
        self.coordinator = coordinator
        self.sessions = {}
        self.pending = {}
        self.close_tasks = set()
        self.closed = False

    @property
    def domain(self):
        return DOMAIN

    def _stream_id(self, source):
        if self.closed or not self.coordinator.config_entry.data.get(
            CONF_LOW_LATENCY, False
        ):
            return None
        try:
            source = str(URL(source).with_user(None))
        except (TypeError, ValueError):
            return None
        return next(
            (
                sid
                for sid, stream in self.coordinator.data["streams"].items()
                if stream.get("webrtc_supported")
                and stream.get("active")
                and stream.get("rtsp_url") == source
            ),
            None,
        )

    @callback
    def async_is_supported(self, stream_source):
        return self._stream_id(stream_source) is not None

    async def async_handle_async_webrtc_offer(
        self, camera, offer_sdp, session_id, send_message
    ):
        sid = self._stream_id(await camera.stream_source())
        if sid is None:
            send_message(
                WebRTCError(
                    "unavailable", "Published stream is not available for WebRTC"
                )
            )
            return
        pending = self.pending[session_id] = _PendingOffer(camera.entity_id, offer_sdp)
        try:
            # HA sends candidates after its session event. The NVR accepts only
            # one WHEP offer, so give TURN a bounded head start before posting.
            if _needs_relay(camera, offer_sdp):
                try:
                    await asyncio.wait_for(pending.ready.wait(), _RELAY_WAIT_SECONDS)
                except TimeoutError:
                    pass
                if session_id not in self.pending:
                    return
            pending.ready.set()
            answer, token = await self.coordinator.client.create_webrtc(
                sid, pending.sdp
            )
            if self.closed or session_id not in self.pending:
                await self.coordinator.client.close_webrtc(sid, token)
                return
            self.sessions[session_id] = (camera.entity_id, sid, token)
            send_message(WebRTCAnswer(answer))
        except (CannotConnect, InvalidAuth):
            send_message(
                WebRTCError(
                    "negotiation_failed",
                    "NVR WebRTC negotiation failed; HLS remains available",
                )
            )
        finally:
            self.pending.pop(session_id, None)

    async def async_on_webrtc_candidate(self, session_id, candidate):
        if pending := self.pending.get(session_id):
            pending.add_relay(candidate)

    @callback
    def async_close_session(self, session_id):
        if pending := self.pending.pop(session_id, None):
            pending.ready.set()
        session = self.sessions.pop(session_id, None)
        if session is not None:
            _, sid, token = session
            task = self.coordinator.hass.async_create_task(
                self.coordinator.client.close_webrtc(sid, token)
            )
            self.close_tasks.add(task)
            task.add_done_callback(self.close_tasks.discard)

    async def async_unregister_camera(self, camera):
        for session_id, pending in tuple(self.pending.items()):
            if pending.entity_id == camera.entity_id:
                self.async_close_session(session_id)
        for session_id, (entity_id, _, _) in tuple(self.sessions.items()):
            if entity_id == camera.entity_id:
                self.async_close_session(session_id)

    async def async_shutdown(self):
        self.closed = True
        for session_id in tuple(self.pending):
            self.async_close_session(session_id)
        for session_id in tuple(self.sessions):
            self.async_close_session(session_id)
        if self.close_tasks:
            await asyncio.gather(*tuple(self.close_tasks), return_exceptions=True)
