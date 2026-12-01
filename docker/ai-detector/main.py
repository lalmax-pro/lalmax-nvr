import os
import time
import json
import base64
import logging
import threading
from typing import Dict
from urllib.parse import quote

import requests
import cv2
import numpy as np
from ultralytics import YOLO
import supervision as sv

from motion import MotionDetector
from regions import compute_regions, reduce_detections
from stationary import StationarySuppressor
from intrusion import IntrusionMonitor, deliver_alarm, load_playback_tokens, load_rules, parse_rtsp_host, select_rtsp_url

logging.basicConfig(level=logging.INFO)
logger = logging.getLogger("gocv-yolo")

# Configuration
NVR_URL = os.getenv("NVR_URL", "http://host.docker.internal:9090")
NVR_AUTH = os.getenv("NVR_AUTH", "")
YOLO_MODEL = os.getenv("YOLO_MODEL", "yolov8n.pt")
CONFIDENCE = float(os.getenv("CONFIDENCE", "0.5"))
NMS_THRESHOLD = float(os.getenv("NMS_THRESHOLD", "0.4"))
FRAME_SKIP = int(os.getenv("FRAME_SKIP", "5"))
SYNC_INTERVAL = int(os.getenv("SYNC_INTERVAL", "30"))
RTSP_PORT = int(os.getenv("RTSP_PORT", "15544"))
RTSP_HOST = os.getenv("NVR_RTSP_HOST", "")
RTSP_USER = os.getenv("RTSP_USER", "")
RTSP_PASSWORD = os.getenv("RTSP_PASSWORD", "")
ALARM_TOKEN = os.getenv("NVR_AI_ALARM_TOKEN", "")

# Motion gating (frigate-style background-averaging detector)
MOTION_ONLY = os.getenv("MOTION_ONLY", "true").lower() == "true"
MOTION_THRESHOLD = int(os.getenv("MOTION_THRESHOLD", "30"))
MOTION_CONTOUR_AREA = int(os.getenv("MOTION_CONTOUR_AREA", "10"))
MOTION_FRAME_HEIGHT = int(os.getenv("MOTION_FRAME_HEIGHT", "100"))
MOTION_LIGHTNING_THRESHOLD = float(os.getenv("MOTION_LIGHTNING_THRESHOLD", "0.8"))
IMPROVE_CONTRAST = os.getenv("IMPROVE_CONTRAST", "true").lower() == "true"

# Region-based detection: motion boxes are clustered into square crops that
# are sent to the model instead of the resized full frame
REGION_MIN_SIZE = int(os.getenv("REGION_MIN_SIZE", "320"))
MAX_REGIONS = int(os.getenv("MAX_REGIONS", "4"))

# Stationary suppression: objects whose position is unchanged for this many
# processed frames stop being reported until they move again
STATIONARY_THRESHOLD = int(os.getenv("STATIONARY_THRESHOLD", "50"))

# Global state
model = None
active_cameras = {}
armed_rules = {}
playback_tokens = {}
alarm_camera_detection_webhook = True
# Per-camera trackers for object tracking
trackers: Dict[str, sv.ByteTrack] = {}
ENABLE_TRACKING = os.getenv("ENABLE_TRACKING", "true").lower() == "true"

# Pipeline counters for the health endpoint
stats_lock = threading.Lock()
stats = {
    "frames_processed": 0,
    "frames_no_motion": 0,
    "inferences": 0,
    "detections_suppressed": 0,
}


def bump_stat(key: str, n: int = 1):
    with stats_lock:
        stats[key] += n


def get_tracker(camera_id: str) -> sv.ByteTrack:
    """Get or create a ByteTrack tracker for a specific camera."""
    if camera_id not in trackers:
        trackers[camera_id] = sv.ByteTrack(
            track_activation_threshold=0.25,
            lost_track_buffer=30,
            minimum_matching_threshold=0.8,
            frame_rate=30
        )
    return trackers[camera_id]

def get_auth_headers():
    headers = {"Content-Type": "application/json"}
    if NVR_AUTH:
        headers["Authorization"] = f"Basic {NVR_AUTH}"
    return headers

def fetch_cameras():
    """Fetch camera list from lalmax-nvr API"""
    try:
        resp = requests.get(
            f"{NVR_URL}/api/cameras",
            headers=get_auth_headers(),
            timeout=10
        )
        if resp.status_code == 200:
            return resp.json()
        else:
            logger.error(f"Failed to fetch cameras: HTTP {resp.status_code}")
    except Exception as e:
        logger.error(f"Failed to fetch cameras: {e}")


def fetch_alarm_rtsp_url(camera_id):
    path = f"/api/cameras/{quote(camera_id, safe='')}/protocols"
    try:
        response = requests.get(f"{NVR_URL.rstrip('/')}{path}", headers=get_auth_headers(), timeout=10)
        response.raise_for_status()
        protocols = response.json().get("protocols") or []
        return select_rtsp_url(protocols, RTSP_USER, RTSP_PASSWORD, RTSP_HOST, playback_tokens)
    except (requests.exceptions.RequestException, ValueError):
        logger.warning("[%s] Could not get NVR playback protocols", camera_id)
        return ""


def refresh_alarm_camera_detection_webhook():
    global alarm_camera_detection_webhook
    try:
        response = requests.get(f"{NVR_URL.rstrip('/')}/api/ai/status", headers=get_auth_headers(), timeout=5)
        response.raise_for_status()
        status = response.json()
    except (requests.exceptions.RequestException, ValueError):
        return
    if isinstance(status, dict):
        alarm_camera_detection_webhook = status.get("available") is True and status.get("backend") == "webhook"


def get_stream_url(camera):
    """Get stream URL for a camera (prefer HTTP-FLV over RTSP)"""
    url = camera.get("url", "")
    camera_id = camera.get("id", "")

    # If URL is already RTSP, use it directly
    if url.startswith("rtsp://"):
        return url

    # For ONVIF cameras, construct HTTP-FLV URL from NVR's lalmax stream
    nvr_host = NVR_URL.replace("http://", "").replace("https://", "").split(":")[0]
    return f"http://{nvr_host}:18080/live/{camera_id}.flv"

def draw_detections(frame, detections):
    """Annotate a detection frame while keeping neighboring labels legible."""
    h, w = frame.shape[:2]
    font = cv2.FONT_HERSHEY_SIMPLEX
    font_scale = min(0.75, max(0.38, w / 1750))
    labels = []
    for det in detections:
        label = det.get("label", "")
        confidence = det.get("confidence", 0)
        box = det.get("box", [])
        track_id = det.get("track_id")
        if len(box) != 4:
            continue

        x, y, bw, bh = box
        x1, y1 = max(0, int(x * w)), max(0, int(y * h))
        x2, y2 = min(w - 1, int((x + bw) * w)), min(h - 1, int((y + bh) * h))
        if x2 <= x1 or y2 <= y1:
            continue

        person = label.casefold() == "person"
        color = (218, 194, 83) if person else (120, 186, 246)
        cv2.rectangle(frame, (x1, y1), (x2, y2), color, 2, cv2.LINE_AA)
        text = f"{label} {confidence:.0%}"
        if track_id is not None:
            text += f" #{track_id}"
        labels.append((person, confidence, text, color, x1, y1, y2))

    occupied = []
    for _, _, text, color, x1, y1, y2 in sorted(labels, key=lambda item: item[:2], reverse=True):
        (text_w, text_h), baseline = cv2.getTextSize(text, font, font_scale, 1)
        tag_w, tag_h = text_w + 14, text_h + baseline + 6
        if tag_w >= w or tag_h >= h:
            continue
        left = min(x1, w - tag_w - 1)
        right = left + tag_w
        # Prefer the upper edge, then use space near the lower edge for overlaps.
        for top in (y1 - tag_h, y1 + 2, y2 + 2, y2 - tag_h):
            bottom = top + tag_h
            if top < 0 or bottom >= h or any(
                left <= placed_right and right >= placed_left and top <= placed_bottom and bottom >= placed_top
                for placed_left, placed_top, placed_right, placed_bottom in occupied
            ):
                continue
            occupied.append((left, top, right, bottom))
            cv2.rectangle(frame, (left, top), (right, bottom), (28, 25, 20), -1)
            cv2.rectangle(frame, (left, top), (left + 2, bottom), color, -1)
            cv2.putText(frame, text, (left + 8, top + text_h + 2), font, font_scale,
                        (245, 246, 248), 1, cv2.LINE_AA)
            break

    return frame

def encode_frame_base64(frame, quality=80):
    """Encode frame to base64 JPEG data URL for multimodal analysis."""
    try:
        encode_param = [cv2.IMWRITE_JPEG_QUALITY, quality]
        _, buffer = cv2.imencode('.jpg', frame, encode_param)
        b64_data = base64.b64encode(buffer).decode('utf-8')
        return f"data:image/jpeg;base64,{b64_data}"
    except Exception as e:
        logger.warning(f"Failed to encode frame: {e}")
        return ""


def encode_alarm_snapshot(frame):
    height, width = frame.shape[:2]
    scale = min(1.0, 1280 / max(height, width))
    if scale < 1:
        frame = cv2.resize(frame, (max(1, round(width * scale)), max(1, round(height * scale))),
                           interpolation=cv2.INTER_AREA)
    for quality in (80, 60):
        ok, jpeg = cv2.imencode(".jpg", frame, [cv2.IMWRITE_JPEG_QUALITY, quality])
        if ok and 0 < jpeg.nbytes <= 2 * 1024 * 1024:
            return base64.b64encode(jpeg).decode("ascii")
    return ""


def send_intrusions(camera_id, events, frame):
    if not events:
        return
    try:
        snapshot = encode_alarm_snapshot(frame)
    except cv2.error:
        snapshot = ""
    if not snapshot:
        logger.warning("[%s] Could not encode the intrusion snapshot", camera_id)
        return
    url = f"{NVR_URL.rstrip('/')}/api/ai/alarms"
    for event in events:
        event["snapshot_jpeg"] = snapshot
        status = deliver_alarm(requests.post, url, ALARM_TOKEN, event)
        if status not in (200, 201):
            logger.warning("[%s] Could not deliver intrusion %s (status %s)",
                           camera_id, event["event_id"], status)

def send_webhook(camera_id, detections, frame_num, frame_read_ms, image_url=""):
    """Send detection results to lalmax-nvr webhook.

    Args:
        camera_id: Camera identifier
        detections: List of detection results
        frame_num: Frame number (PTS)
        frame_read_ms: Unix time in milliseconds when the detector read the frame
        image_url: Optional base64 encoded image for multimodal analysis
    """
    payload = {
        "camera_id": camera_id,
        "pts": frame_num,
        "timestamp": frame_read_ms,
        "detections": detections
    }

    # Include image for multimodal LLM analysis
    if image_url:
        payload["image_url"] = image_url

    try:
        resp = requests.post(
            f"{NVR_URL}/api/ai/webhook",
            json=payload,
            headers=get_auth_headers(),
            timeout=5
        )
        if resp.status_code == 200:
            labels = [d["label"] for d in detections]
            logger.info(f"[{camera_id}] Webhook sent: {len(detections)} objects {labels}")
        else:
            logger.warning(f"Webhook returned status {resp.status_code}")
    except Exception as e:
        logger.error(f"Failed to send webhook: {e}")


def detect_in_regions(frame, detection_regions):
    """Run the model on each region crop and map boxes back to frame coordinates.

    Returns a list of dicts with label, class_id, confidence, box_xyxy (pixels).
    """
    detections = []
    for (rx0, ry0, rx1, ry1) in detection_regions:
        crop = frame[ry0:ry1, rx0:rx1]
        if crop.size == 0:
            continue
        bump_stat("inferences")
        results = model(crop, conf=CONFIDENCE, iou=NMS_THRESHOLD, verbose=False)
        for result in results:
            boxes = result.boxes
            if boxes is None:
                continue
            for box in boxes:
                x1, y1, x2, y2 = box.xyxy[0].tolist()
                detections.append({
                    "label": model.names[int(box.cls[0])],
                    "class_id": int(box.cls[0]),
                    "confidence": float(box.conf[0]),
                    "box_xyxy": (rx0 + x1, ry0 + y1, rx0 + x2, ry0 + y2),
                })
    return detections


def track_detections(camera_id, merged):
    tracker = get_tracker(camera_id)
    sv_detections = sv.Detections(
        xyxy=np.array([d["box_xyxy"] for d in merged], dtype=np.float32).reshape(-1, 4),
        confidence=np.array([d["confidence"] for d in merged], dtype=np.float32),
        class_id=np.array([d["class_id"] for d in merged], dtype=int),
    )
    sv_detections = tracker.update_with_detections(sv_detections)

    payload = []
    for i in range(len(sv_detections)):
        x1, y1, x2, y2 = sv_detections.xyxy[i]
        class_id = int(sv_detections.class_id[i]) if sv_detections.class_id is not None else 0
        confidence = float(sv_detections.confidence[i]) if sv_detections.confidence is not None else 0.0
        track_id = sv_detections.tracker_id[i] if sv_detections.tracker_id is not None else None

        payload.append({
            "class_id": class_id,
            "confidence": confidence,
            "box_xyxy": (int(x1), int(y1), int(x2), int(y2)),
            "track_id": int(track_id) if track_id is not None else None,
        })
    return payload


def filter_stationary(tracks, suppressor):
    payload = []
    active_boxes = []
    for detection in tracks:
        track_id = detection["track_id"]
        box_xyxy = detection["box_xyxy"]
        state = "active"
        if track_id is not None:
            state = suppressor.update(track_id, box_xyxy)
        if state == "stationary":
            bump_stat("detections_suppressed")
            continue
        if state == "active":
            active_boxes.append(box_xyxy)

        payload.append(detection)
    return payload, active_boxes


def alarm_detections(tracks, width, height):
    for track in tracks:
        if model.names[track["class_id"]] != "person" or track["track_id"] is None:
            continue
        x1, y1, x2, y2 = track["box_xyxy"]
        left, top = max(0, x1), max(0, y1)
        right, bottom = min(width, x2), min(height, y2)
        if right <= left or bottom <= top:
            continue
        yield {
            "label": "person",
            "track_id": track["track_id"],
            "box": [left / width, top / height, (right - left) / width, (bottom - top) / height],
        }


def process_stream(camera_id, camera_name, stream_url, rules, stop_event):
    """Process both detections and optional intrusion rules from one stream."""
    logger.info("[%s] Starting AI detection for %s", camera_id, camera_name)
    intrusion_monitor = IntrusionMonitor(rules) if rules else None

    while not stop_event.is_set():
        cap = None
        reconnect_delay = 2
        try:
            if intrusion_monitor:
                stream_url = fetch_alarm_rtsp_url(camera_id)
                if not stream_url:
                    logger.warning("[%s] NVR RTSP playback is unavailable; retrying", camera_id)
                    stop_event.wait(5)
                    continue
                cap = cv2.VideoCapture(stream_url, cv2.CAP_FFMPEG, [
                    cv2.CAP_PROP_OPEN_TIMEOUT_MSEC, 5000,
                    cv2.CAP_PROP_READ_TIMEOUT_MSEC, 5000,
                ])
            else:
                cap = cv2.VideoCapture(stream_url)
            if not cap.isOpened():
                logger.error(f"[{camera_id}] Failed to open stream, retrying in 5s...")
                stop_event.wait(5)
                continue

            logger.info(f"[{camera_id}] Connected to stream")
            frame_count = 0
            motion_detector = None  # created once frame size is known
            suppressor = StationarySuppressor(STATIONARY_THRESHOLD)
            # boxes of actively moving tracked objects from the previous
            # processed frame; they get regions even without motion
            object_boxes = []

            while not stop_event.is_set():
                ret, frame = cap.read()
                if not ret:
                    logger.warning(f"[{camera_id}] Stream ended, reconnecting...")
                    break

                frame_count += 1
                if frame_count % FRAME_SKIP != 0:
                    continue

                frame_read_ms = time.time_ns() // 1_000_000
                bump_stat("frames_processed")
                h, w = frame.shape[:2]

                # motion gating: cluster motion + tracked object boxes into
                # square regions; only those crops go through the model
                if MOTION_ONLY and intrusion_monitor is None:
                    if motion_detector is None:
                        motion_detector = MotionDetector(
                            (h, w),
                            threshold=MOTION_THRESHOLD,
                            contour_area=MOTION_CONTOUR_AREA,
                            frame_height=MOTION_FRAME_HEIGHT,
                            lightning_threshold=MOTION_LIGHTNING_THRESHOLD,
                            improve_contrast=IMPROVE_CONTRAST,
                        )
                    motion_boxes = motion_detector.detect(frame)
                    candidate_boxes = list(motion_boxes) + object_boxes
                    if not candidate_boxes:
                        bump_stat("frames_no_motion")
                        object_boxes = []
                        suppressor.prune()
                        continue
                    detection_regions = compute_regions((h, w), candidate_boxes, REGION_MIN_SIZE)
                    if len(detection_regions) > MAX_REGIONS:
                        # too many regions: one full-frame pass is cheaper
                        detection_regions = [(0, 0, w, h)]
                else:
                    detection_regions = [(0, 0, w, h)]

                raw_detections = detect_in_regions(frame, detection_regions)
                merged = reduce_detections(raw_detections)

                tracks = []
                if intrusion_monitor or (merged and ENABLE_TRACKING):
                    tracks = track_detections(camera_id, merged)
                if intrusion_monitor:
                    events = intrusion_monitor.observe(alarm_detections(tracks, w, h))
                    send_intrusions(camera_id, events, frame)

                detections = []
                if merged and ENABLE_TRACKING:
                    payload, object_boxes = filter_stationary(tracks, suppressor)
                    for p in payload:
                        x1, y1, x2, y2 = p["box_xyxy"]
                        detections.append({
                            "label": model.names[p["class_id"]],
                            "confidence": p["confidence"],
                            "box": [x1 / w, y1 / h, (x2 - x1) / w, (y2 - y1) / h],
                            "track_id": p["track_id"],
                        })
                elif merged:
                    object_boxes = [d["box_xyxy"] for d in merged]
                    for d in merged:
                        x1, y1, x2, y2 = d["box_xyxy"]
                        detections.append({
                            "label": d["label"],
                            "confidence": d["confidence"],
                            "box": [x1 / w, y1 / h, (x2 - x1) / w, (y2 - y1) / h],
                        })
                else:
                    object_boxes = []

                suppressor.prune()

                if detections and (intrusion_monitor is None or alarm_camera_detection_webhook):
                    logger.info(f"[{camera_id}] Detected {len(detections)} objects in {len(detection_regions)} region(s)")
                    # Draw detections on frame and encode
                    annotated_frame = draw_detections(frame.copy(), detections)
                    image_url = encode_frame_base64(annotated_frame)
                    send_webhook(camera_id, detections, frame_count, frame_read_ms, image_url)
                elif not detections:
                    logger.debug(f"[{camera_id}] Frame {frame_count}: No objects detected")

        except Exception as e:
            # Capture errors can contain the authenticated playback URL.
            logger.error("[%s] Detector error: %s", camera_id, type(e).__name__ if intrusion_monitor else e)
            reconnect_delay = 5
        finally:
            if cap is not None:
                cap.release()
        stop_event.wait(reconnect_delay)

def sync_cameras():
    """Start new camera workers and stop armed workers for disabled devices."""
    cameras = fetch_cameras()
    if not isinstance(cameras, list):
        return
    if armed_rules:
        refresh_alarm_camera_detection_webhook()

    enabled_ids = {camera.get("id") for camera in cameras if camera.get("enabled")}
    for camera_id in armed_rules:
        task = active_cameras.get(camera_id)
        if task is None:
            continue
        thread, stop_event = task
        if camera_id not in enabled_ids:
            stop_event.set()
        if not thread.is_alive():
            active_cameras.pop(camera_id, None)
            trackers.pop(camera_id, None)

    for cam in cameras:
        cam_id = cam.get("id", "")
        if not cam_id:
            continue

        if not cam.get("enabled", False):
            continue

        rules = armed_rules.get(cam_id, ())
        protocol = cam.get("protocol", "")
        if not rules and protocol not in ("onvif", "rtsp"):
            continue

        if cam_id in active_cameras:
            continue

        stream_url = "" if rules else get_stream_url(cam)
        stop_event = threading.Event()

        # Start processing in a separate thread
        thread = threading.Thread(
            target=process_stream,
            args=(cam_id, cam.get("name", "Unknown"), stream_url, rules, stop_event),
            daemon=True
        )
        active_cameras[cam_id] = (thread, stop_event)
        thread.start()
        logger.info(f"Started processing for camera: {cam_id}")

def camera_sync_loop():
    """Periodically sync camera list"""
    while True:
        try:
            sync_cameras()
        except Exception as e:
            logger.error(f"Camera sync error: {e}")
        time.sleep(SYNC_INTERVAL)

def health_check():
    """Simple health check endpoint"""
    from http.server import HTTPServer, BaseHTTPRequestHandler

    class HealthHandler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path == "/health":
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                with stats_lock:
                    pipeline = dict(stats)
                response = {
                    "status": "healthy",
                    "model": YOLO_MODEL,
                    "active_cameras": len(active_cameras),
                    "pipeline": pipeline
                }
                self.wfile.write(json.dumps(response).encode())
            else:
                self.send_response(404)
                self.end_headers()

        def log_message(self, format, *args):
            pass  # Suppress health check logs

    port = int(os.getenv("PORT", "8080"))
    server = HTTPServer(("0.0.0.0", port), HealthHandler)
    logger.info(f"Health server listening on :{port}")
    server.serve_forever()

def main():
    global model, armed_rules, playback_tokens, RTSP_HOST

    try:
        if FRAME_SKIP < 1:
            raise ValueError("FRAME_SKIP must be a positive integer")
        if not 0 <= CONFIDENCE <= 1 or not 0 <= NMS_THRESHOLD <= 1:
            raise ValueError("CONFIDENCE and NMS_THRESHOLD must be between 0 and 1")
        armed_rules = load_rules(os.getenv("NVR_AI_RULES_FILE", ""))
        if armed_rules:
            if not ALARM_TOKEN or ALARM_TOKEN != ALARM_TOKEN.strip():
                raise ValueError("NVR_AI_ALARM_TOKEN is required for intrusion rules")
            if RTSP_PASSWORD and not RTSP_USER:
                raise ValueError("RTSP_USER is required when RTSP_PASSWORD is set")
            RTSP_HOST = parse_rtsp_host(RTSP_HOST)
            playback_tokens = load_playback_tokens(os.getenv("NVR_RTSP_PLAYBACK_TOKENS", ""))
    except (OSError, ValueError) as error:
        raise SystemExit(f"Invalid AI detector configuration: {error}") from None

    logger.info(f"NVR URL: {NVR_URL}")
    logger.info(f"YOLO Model: {YOLO_MODEL}")
    logger.info(f"Confidence: {CONFIDENCE}")
    logger.info(f"Frame Skip: {FRAME_SKIP}")
    logger.info(f"Motion gating: {MOTION_ONLY} (threshold={MOTION_THRESHOLD}, region_min={REGION_MIN_SIZE}, stationary_threshold={STATIONARY_THRESHOLD})")
    if armed_rules:
        logger.info("Intrusion rules enabled for %d cameras", len(armed_rules))

    # Load YOLO model
    logger.info(f"Loading YOLO model: {YOLO_MODEL}")
    model = YOLO(YOLO_MODEL)
    logger.info("YOLO model loaded successfully")

    # Start health check server
    health_thread = threading.Thread(target=health_check, daemon=True)
    health_thread.start()

    # Start camera sync loop
    sync_thread = threading.Thread(target=camera_sync_loop, daemon=True)
    sync_thread.start()

    # Keep running
    logger.info("Service started, waiting for cameras...")
    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        logger.info("Shutting down...")

if __name__ == "__main__":
    main()
