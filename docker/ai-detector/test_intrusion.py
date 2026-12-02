import json
import tempfile
import unittest
from datetime import datetime
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import parse_qs, urlsplit

from intrusion import (
    IntrusionMonitor, Rule, deliver_alarm, load_playback_tokens, load_rules, parse_rtsp_host,
    point_in_polygon, select_rtsp_url,
)


ZONE = ((0.3, 0.3), (0.8, 0.3), (0.8, 0.8), (0.3, 0.8))
RULE = Rule("front-person", "camera-1", "front-door", "person", ZONE)
INSIDE = {"label": "person", "track_id": 1, "box": [0.25, 0.35, 0.15, 0.3]}
OUTSIDE = {"label": "person", "track_id": 1, "box": [0.1, 0.1, 0.2, 0.2]}


class IntrusionTests(unittest.TestCase):
    def test_detects_center_entry_once_until_exit_and_reentry(self):
        monitor = IntrusionMonitor([RULE])
        self.assertEqual(monitor.observe([OUTSIDE], now=0), [])
        first, = monitor.observe([INSIDE], now=1)
        self.assertEqual(first["camera_id"], RULE.camera_id)
        self.assertEqual(first["rule_id"], RULE.id)
        self.assertEqual(first["zone_id"], RULE.zone_id)
        self.assertEqual(first["label"], "person")
        self.assertEqual(first["track_id"], 1)
        self.assertEqual(first["box"], INSIDE["box"])
        self.assertEqual(first["type"], "ai_intrusion")
        self.assertIsNotNone(datetime.fromisoformat(first["occurred_at"]).tzinfo)
        self.assertEqual(monitor.observe([INSIDE], now=2), [])
        self.assertEqual(monitor.observe([OUTSIDE], now=3), [])
        second, = monitor.observe([INSIDE], now=4)
        self.assertNotEqual(first["event_id"], second["event_id"])

    def test_initially_inside_and_lost_track_expiry(self):
        monitor = IntrusionMonitor([RULE], lost_track_seconds=5)
        self.assertEqual(len(monitor.observe([INSIDE], now=0)), 1)
        self.assertEqual(monitor.observe([], now=1), [])
        self.assertEqual(monitor.observe([INSIDE], now=2), [])
        self.assertEqual(monitor.observe([], now=7), [])
        self.assertEqual(len(monitor.observe([INSIDE], now=8)), 1)

    def test_overlapping_box_with_outside_center_does_not_trigger(self):
        monitor = IntrusionMonitor([RULE])
        overlaps_zone = {**INSIDE, "box": [0.12, 0.45, 0.30, 0.30]}
        self.assertEqual(monitor.observe([overlaps_zone], now=0), [])
        alarm, = monitor.observe([INSIDE], now=1)
        self.assertEqual(alarm["track_id"], INSIDE["track_id"])

    def test_continuously_observed_track_does_not_rearm_after_delivery_stall(self):
        monitor = IntrusionMonitor([RULE], lost_track_seconds=5)
        self.assertEqual(len(monitor.observe([INSIDE], now=0)), 1)
        self.assertEqual(monitor.observe([INSIDE], now=15), [])

    def test_ignores_other_labels_and_tracks_each_person_and_rule(self):
        other = Rule("hall-person", "camera-1", "hall", "person", ZONE)
        monitor = IntrusionMonitor([RULE, other])
        self.assertEqual(monitor.observe([
            {**INSIDE, "label": "car"}, {**INSIDE, "track_id": None},
        ], now=0), [])
        first = monitor.observe([INSIDE], now=1)
        self.assertEqual([event["rule_id"] for event in first], [RULE.id, other.id])
        second = monitor.observe([INSIDE, {**INSIDE, "track_id": 2}], now=2)
        self.assertEqual([event["track_id"] for event in second], [2, 2])

    def test_concave_polygon_does_not_include_notch(self):
        polygon = ((0, 0), (1, 0), (1, 1), (0.5, 0.5), (0, 1))
        self.assertTrue(point_in_polygon((0.5, 0.3), polygon))
        self.assertFalse(point_in_polygon((0.5, 0.8), polygon))


class ConfigTests(unittest.TestCase):
    def load(self, config):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "rules.json"
            path.write_text(json.dumps(config), encoding="utf-8")
            return load_rules(path)

    def test_absent_or_empty_rules_are_optional(self):
        self.assertEqual(load_rules(""), {})
        self.assertEqual(self.load({"rules": []}), {})

    def test_rules_group_by_camera(self):
        entry = {"id": RULE.id, "camera_id": RULE.camera_id, "zone_id": RULE.zone_id,
                 "label": RULE.label, "points": ZONE}
        self.assertEqual(self.load({"rules": [entry]}), {RULE.camera_id: [RULE]})
        with self.assertRaisesRegex(ValueError, "repeats an id"):
            self.load({"rules": [entry, entry]})

    def test_same_rule_and_track_ids_keep_separate_state_per_camera(self):
        front_entry = {"id": RULE.id, "camera_id": RULE.camera_id, "zone_id": RULE.zone_id,
                       "label": RULE.label, "points": ZONE}
        back_entry = {**front_entry, "camera_id": "camera-2", "zone_id": "back-door"}
        rules = self.load({"rules": [front_entry, back_entry]})
        front = IntrusionMonitor(rules["camera-1"])
        back = IntrusionMonitor(rules["camera-2"])

        front_alarm, = front.observe([INSIDE], now=0)
        self.assertEqual((front_alarm["camera_id"], front_alarm["zone_id"]), ("camera-1", "front-door"))
        self.assertEqual(back.observe([OUTSIDE], now=0), [])
        back_alarm, = back.observe([INSIDE], now=1)
        self.assertEqual((back_alarm["camera_id"], back_alarm["zone_id"]), ("camera-2", "back-door"))
        self.assertEqual(front_alarm["track_id"], back_alarm["track_id"])
        self.assertEqual(front_alarm["rule_id"], back_alarm["rule_id"])
        self.assertNotEqual(front_alarm["event_id"], back_alarm["event_id"])
        self.assertEqual(front.observe([INSIDE], now=1), [])
        self.assertEqual(back.observe([INSIDE], now=2), [])

    def test_invalid_rule_geometry_or_label_is_rejected(self):
        entry = {"id": RULE.id, "camera_id": RULE.camera_id, "zone_id": RULE.zone_id,
                 "label": RULE.label, "points": ZONE}
        for changes, message in (
            ({"label": "car"}, "label person"),
            ({"points": ((-1, 0), (0, 1), (1, 1))}, "normalized"),
            ({"points": ((False, 0), (0, 1), (1, 1))}, "normalized"),
            ({"points": ((0, 0), (0.5, 0.5), (1, 1))}, "nonzero area"),
            ({"id": "门" * 43}, "exceeds 128 bytes"),
        ):
            with self.subTest(changes=changes), self.assertRaisesRegex(ValueError, message):
                self.load({"rules": [{**entry, **changes}]})


class RTSPTests(unittest.TestCase):
    def test_selects_available_nvr_rtsp_and_keeps_existing_credentials(self):
        url = "rtsp://original:p%40ss@nvr:15544/live/stream-1?track=1&token=existing"
        protocols = [
            {"Protocol": "hls", "Available": True, "PlayURL": "http://nvr/main.m3u8"},
            {"Protocol": "rtsp", "Available": False, "PlayURL": "rtsp://nvr/live/unavailable"},
            {"Protocol": "rtsp", "Available": True, "PlayURL": url},
        ]
        self.assertEqual(select_rtsp_url(protocols, "new", "new", playback_tokens={"stream-1": "new"}), url)
        self.assertEqual(select_rtsp_url(protocols[:-1]), "")

    def test_replaces_host_and_adds_credentials_and_stream_scoped_token(self):
        protocols = [{"protocol": "rtsp", "available": True,
                      "play_url": "rtsp://127.0.0.1:15544/live/sub%20stream?track=1"}]
        tokens = load_playback_tokens('{"sub stream":"token&space valid"}')
        host = parse_rtsp_host("::1")
        prepared = select_rtsp_url(protocols, "viewer@id", "secret/word", host, tokens)
        parts = urlsplit(prepared)
        self.assertEqual(parts.netloc, "viewer%40id:secret%2Fword@[::1]:15544")
        self.assertEqual(parts.path, "/live/sub%20stream")
        self.assertEqual(parse_qs(parts.query), {"track": ["1"], "token": ["token&space valid"]})
        with self.assertRaises(ValueError):
            parse_rtsp_host("nvr:15544")


class DeliveryTests(unittest.TestCase):
    def test_retries_transient_errors_with_the_same_body_and_bearer_token(self):
        calls = []
        replies = iter([TimeoutError(), 503, 201])

        def post(url, **fields):
            calls.append((url, fields))
            reply = next(replies)
            if isinstance(reply, Exception):
                raise reply
            return SimpleNamespace(status_code=reply)

        event = {"event_id": "steady-id", "snapshot_jpeg": "c25hcHNob3Q="}
        delayed = []
        url = "http://nvr/api/ai/alarms"
        self.assertEqual(deliver_alarm(post, url, "testing", event, sleep=delayed.append), 201)
        self.assertEqual(delayed, [0.25, 0.5])
        self.assertEqual(calls, [(url, {"json": event, "headers": {"Authorization": "Bearer testing"},
                                       "timeout": 5, "allow_redirects": False})] * 3)

    def test_does_not_retry_a_nontransient_rejection(self):
        calls = []

        def post(url, **fields):
            calls.append(url)
            return SimpleNamespace(status_code=401)

        url = "http://nvr/api/ai/alarms"
        self.assertEqual(deliver_alarm(post, url, "testing", {}), 401)
        self.assertEqual(calls, [url])


if __name__ == "__main__":
    unittest.main()
