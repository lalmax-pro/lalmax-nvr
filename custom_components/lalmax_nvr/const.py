"""Constants for lalmax-nvr."""

DOMAIN = "lalmax_nvr"
CONF_LOW_LATENCY = "low_latency"
CONF_RTSP_USERNAME = "rtsp_username"
CONF_RTSP_PASSWORD = "rtsp_password"
CATALOG_PATH = "api/integrations/home-assistant"

EVENT_TYPES = [
    "ai_detection",
    "ai_intrusion",
    "motion",
    "mqtt_trigger",
    "recorder_reconnected",
    "health",
]
