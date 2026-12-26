"""Detection pulses and recording diagnostics for published streams."""

from datetime import timedelta
from urllib.parse import quote

from homeassistant.components.binary_sensor import (
    BinarySensorDeviceClass,
    BinarySensorEntity,
)
from homeassistant.const import EntityCategory
from homeassistant.core import callback
from homeassistant.helpers import entity_registry as er
from homeassistant.helpers.event import async_call_later

from .const import (
    CONF_DETECTION_HOLD_SECONDS,
    CONF_DETECTION_LABELS,
    DEFAULT_DETECTION_HOLD_SECONDS,
    DETECTION_LABELS,
    DOMAIN,
)
from .push_entity import NVRPushEntity, NVRStreamEntity, async_setup_push_entities

PARALLEL_UPDATES = 0


def _label_suffix(label):
    return f"ai_label.{quote(label, safe='')}"


async def async_setup_entry(hass, entry, async_add_entities):
    hold_seconds = entry.data.get(
        CONF_DETECTION_HOLD_SECONDS, DEFAULT_DETECTION_HOLD_SECONDS
    )
    extra = entry.data.get(CONF_DETECTION_LABELS, ())
    selected = {_label_suffix(label) for label in extra}
    registry = er.async_get(hass)
    for entity in er.async_entries_for_config_entry(registry, entry.entry_id):
        suffix = entity.unique_id.rsplit(":", 1)[-1]
        if (
            entity.domain == "binary_sensor"
            and entity.platform == DOMAIN
            and suffix.startswith("ai_label.")
            and suffix not in selected
        ):
            registry.async_remove(entity.entity_id)

    async_setup_push_entities(
        hass,
        entry,
        async_add_entities,
        "binary_sensor",
        lambda coordinator, entry, sid: [
            NVRDetection(coordinator, entry, sid, kind, hold_seconds)
            for kind in (*DETECTION_LABELS, *extra)
        ],
    )

    async_setup_push_entities(
        hass,
        entry,
        async_add_entities,
        "binary_sensor",
        lambda coordinator, entry, sid: [
            NVRRecordingSensor(coordinator, entry, sid, key)
            for key in ("active", "problem", "plan_enabled")
        ],
        feature="recording",
    )


class NVRRecordingSensor(NVRStreamEntity, BinarySensorEntity):
    _attr_entity_category = EntityCategory.DIAGNOSTIC

    def __init__(self, coordinator, entry, sid, key):
        super().__init__(coordinator, entry, sid, "recording_" + key)
        self.key = key
        self._attr_translation_key = "recording_" + key
        if key == "problem":
            self._attr_device_class = BinarySensorDeviceClass.PROBLEM

    @property
    def is_on(self):
        stream = self.coordinator.data["streams"].get(self.stream_id, {})
        recording = stream.get("recording")
        if not isinstance(recording, dict):
            return None
        value = recording.get(self.key)
        return value if isinstance(value, bool) else None


class NVRDetection(NVRPushEntity, BinarySensorEntity):
    _attr_is_on = False

    def __init__(
        self, coordinator, entry, sid, kind, hold_seconds=DEFAULT_DETECTION_HOLD_SECONDS
    ):
        builtin = kind in DETECTION_LABELS
        super().__init__(
            coordinator, entry, sid, kind if builtin else _label_suffix(kind)
        )
        self.hold = timedelta(seconds=hold_seconds)
        self.kind = kind
        self.labels = DETECTION_LABELS.get(kind, {kind})
        if builtin:
            self._attr_translation_key = kind
        else:
            self._attr_name = kind
        self._attr_device_class = (
            BinarySensorDeviceClass.MOTION
            if kind == "motion"
            else BinarySensorDeviceClass.OCCUPANCY
        )
        self._cancel_clear = None

    @callback
    def _clear(self, _=None):
        self._cancel_timer()
        self._attr_is_on = False
        self.async_write_ha_state()

    @callback
    def _cancel_timer(self):
        if self._cancel_clear:
            self._cancel_clear()
            self._cancel_clear = None

    @callback
    def _handle_event(self, event):
        if not self.available:
            self._clear()
            return
        if (
            event
            and not event.get("replayed")
            and event["stream_id"] == self.stream_id
            and (
                event["type"] == "motion"
                and self.kind == "motion"
                or event["type"] in ("ai_detection", "ai_intrusion")
                and self.labels.intersection(event["labels"])
            )
        ):
            self._cancel_timer()
            self._attr_is_on = True
            self._cancel_clear = async_call_later(self.hass, self.hold, self._clear)
        super()._handle_event(event)

    @callback
    def _handle_coordinator_update(self):
        if not self.available:
            self._clear()
        super()._handle_coordinator_update()

    async def async_will_remove_from_hass(self):
        self._cancel_timer()
        await super().async_will_remove_from_hass()
