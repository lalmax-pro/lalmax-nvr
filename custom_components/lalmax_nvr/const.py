"""Constants for lalmax-nvr."""

DOMAIN = "lalmax_nvr"
CONF_DETECTION_HOLD_SECONDS = "detection_hold_seconds"
DEFAULT_DETECTION_HOLD_SECONDS = 60
CONF_DETECTION_LABELS = "detection_labels"
CONF_LOW_LATENCY = "low_latency"
CONF_RTSP_USERNAME = "rtsp_username"
CONF_RTSP_PASSWORD = "rtsp_password"
CATALOG_PATH = "api/integrations/home-assistant"

DETECTION_LABELS = {
    "motion": {"motion"},
    "person": {"person", "human"},
    "vehicle": {"car", "truck", "bus", "motorcycle", "bicycle", "vehicle"},
}

EVENT_TYPES = [
    "ai_detection",
    "ai_intrusion",
    "motion",
    "mqtt_trigger",
    "recorder_reconnected",
    "health",
]
