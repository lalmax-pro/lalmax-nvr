"""Per-camera polygon intrusion rules for the detector worker."""

import json
import time
from dataclasses import dataclass
from datetime import datetime, timezone
from ipaddress import IPv6Address
from urllib.parse import parse_qsl, quote, unquote, urlencode, urlsplit, urlunsplit
from uuid import uuid4


@dataclass(frozen=True)
class Rule:
    id: str
    camera_id: str
    zone_id: str
    label: str
    points: tuple[tuple[float, float], ...]


def load_rules(path):
    if not path:
        return {}

    with open(path, encoding="utf-8") as file:
        config = json.load(file)
    if not isinstance(config, dict) or not isinstance(config.get("rules"), list):
        raise ValueError("intrusion configuration requires a rules array")

    rules = {}
    seen = set()
    for index, item in enumerate(config["rules"], start=1):
        if not isinstance(item, dict):
            raise ValueError(f"intrusion rule {index} must be an object")
        for key in ("id", "camera_id", "zone_id"):
            value = item.get(key)
            if not isinstance(value, str) or not value or value != value.strip():
                raise ValueError(f"intrusion rule {index} requires a nonempty {key}")
            if key != "camera_id" and len(value.encode("utf-8")) > 128:
                raise ValueError(f"intrusion rule {index} {key} exceeds 128 bytes")
        if item.get("label") != "person":
            raise ValueError(f"intrusion rule {index} requires label person")
        points = item.get("points")
        if not isinstance(points, list) or not all(_valid_point(point) for point in points):
            raise ValueError(f"intrusion rule {index} requires normalized [x, y] points")
        polygon = tuple(tuple(point) for point in points)
        if len(set(polygon)) < 3 or not _polygon_has_area(polygon):
            raise ValueError(f"intrusion rule {index} requires a polygon with nonzero area")

        rule = Rule(item["id"], item["camera_id"], item["zone_id"], item["label"], polygon)
        key = (rule.camera_id, rule.id)
        if key in seen:
            raise ValueError(f"intrusion rule {index} repeats an id for the same camera")
        seen.add(key)
        rules.setdefault(rule.camera_id, []).append(rule)
    return rules


def _valid_point(point):
    return (isinstance(point, list) and len(point) == 2
            and all(type(value) in (float, int) and 0 <= value <= 1 for value in point))


def _polygon_has_area(points):
    edges = zip(points, points[1:] + points[:1])
    return abs(sum(x1 * y2 - x2 * y1 for (x1, y1), (x2, y2) in edges)) > 1e-12


def point_in_polygon(point, polygon):
    # Adapted from rebucca CameraPipeline._point_in_polygon, MIT licensed.
    # https://github.com/yuturuishi/rebucca/blob/98b8e4b3adda6ebc01723298b50c8cf73dd2b9aa/app/analysis/pipeline.py#L1038-L1052
    x, y = point
    inside = False
    previous_x, previous_y = polygon[-1]
    for current_x, current_y in polygon:
        if (current_y > y) != (previous_y > y):
            crossing_x = current_x + (previous_x - current_x) * (y - current_y) / (previous_y - current_y)
            if x < crossing_x:
                inside = not inside
        previous_x, previous_y = current_x, current_y
    return inside


class IntrusionMonitor:
    """Track whether a person is inside each rule's polygon.

    A track first seen inside also triggers. Missing observations retain state for
    a short period, so a transient missed detection does not re-arm the rule.
    """

    def __init__(self, rules, lost_track_seconds=10):
        self.rules = rules
        self.lost_track_seconds = lost_track_seconds
        self.tracks = {}

    def observe(self, detections, now=None):
        now = time.monotonic() if now is None else now
        events = []
        for detection in detections:
            track_id = detection.get("track_id")
            if track_id is None:
                continue
            x, y, width, height = detection["box"]
            center = (x + width / 2, y + height / 2)
            for rule in self.rules:
                if rule.label != detection["label"]:
                    continue
                key = (rule.id, track_id)
                if not point_in_polygon(center, rule.points):
                    self.tracks.pop(key, None)
                    continue

                entered = key not in self.tracks
                self.tracks[key] = now
                if entered:
                    events.append({
                        "event_id": str(uuid4()),
                        "camera_id": rule.camera_id,
                        "rule_id": rule.id,
                        "zone_id": rule.zone_id,
                        "type": "ai_intrusion",
                        "occurred_at": datetime.now(timezone.utc).isoformat(),
                        "label": detection["label"],
                        "track_id": track_id,
                        "box": detection["box"],
                    })

        # Expire only tracks still missing after this observation. A long decode
        # or delivery stall alone should not re-arm a continuously seen track.
        cutoff = now - self.lost_track_seconds
        for key, last_seen in list(self.tracks.items()):
            if last_seen <= cutoff:
                del self.tracks[key]
        return events


def load_playback_tokens(value):
    if not value:
        return {}
    tokens = json.loads(value)
    if not isinstance(tokens, dict) or not all(
        key and isinstance(token, str) and token for key, token in tokens.items()
    ):
        raise ValueError("NVR_RTSP_PLAYBACK_TOKENS requires a JSON object of stream IDs and tokens")
    return tokens


def parse_rtsp_host(value):
    if not value:
        return ""
    host = value.strip("[]")
    if ":" in host:
        try:
            return f"[{IPv6Address(host)}]"
        except ValueError:
            pass
    elif host.strip(".") and all(
        char.isascii() and (char.isalnum() or char in ".-_") for char in host
    ):
        return host
    raise ValueError("NVR_RTSP_HOST requires a hostname or IP address with no port")


def select_rtsp_url(protocols, username="", password="", host="", playback_tokens=None):
    """Select NVR's published RTSP URL and retain any credentials or token."""
    for protocol in protocols:
        if not isinstance(protocol, dict):
            continue
        name = protocol.get("Protocol", protocol.get("protocol"))
        available = protocol.get("Available", protocol.get("available"))
        url = protocol.get("PlayURL", protocol.get("play_url"))
        if name != "rtsp" or not available or not isinstance(url, str):
            continue
        try:
            parts = urlsplit(url)
            if parts.scheme not in ("rtsp", "rtsps") or not parts.hostname:
                continue
            port = parts.port
        except ValueError:
            continue
        credentials, separator, authority = parts.netloc.rpartition("@")
        if not separator and username:
            credentials = f"{quote(username, safe='')}:{quote(password, safe='')}"
            separator = "@"
        if host:
            authority = host
            if port is not None:
                authority = f"{authority}:{port}"

        query = parts.query
        stream_id = unquote(parts.path.rstrip("/").rsplit("/", 1)[-1])
        token = (playback_tokens or {}).get(stream_id)
        if token and not any(key == "token" for key, _ in parse_qsl(query, keep_blank_values=True)):
            query = "&".join(part for part in (query, urlencode({"token": token})) if part)

        return urlunsplit(parts._replace(netloc=f"{credentials}{separator}{authority}", query=query))
    return ""


def deliver_alarm(post, url, token, event, sleep=time.sleep):
    """Return HTTP status after up to three attempts with the same event ID."""
    status = None
    for delay in (0.0, 0.25, 0.5):
        if delay:
            sleep(delay)
        try:
            response = post(url, json=event, headers={"Authorization": f"Bearer {token}"},
                            timeout=5, allow_redirects=False)
        except OSError:
            status = None
        else:
            status = response.status_code
            if status not in (408, 429) and status < 500:
                return status
    return status
