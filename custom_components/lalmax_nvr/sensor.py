"""Storage diagnostics from the NVR catalog."""

from homeassistant.components.sensor import (
    SensorDeviceClass,
    SensorEntity,
    SensorStateClass,
)
from homeassistant.const import CONF_URL, EntityCategory, UnitOfInformation
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .const import DOMAIN

PARALLEL_UPDATES = 0


async def async_setup_entry(hass, entry, async_add_entities):
    async_add_entities([NVRStorageFree(entry)])


class NVRStorageFree(CoordinatorEntity, SensorEntity):
    _attr_has_entity_name = True
    _attr_translation_key = "storage_free"
    _attr_device_class = SensorDeviceClass.DATA_SIZE
    _attr_state_class = SensorStateClass.MEASUREMENT
    _attr_entity_category = EntityCategory.DIAGNOSTIC
    _attr_native_unit_of_measurement = UnitOfInformation.BYTES
    _attr_suggested_unit_of_measurement = UnitOfInformation.GIBIBYTES
    _attr_suggested_display_precision = 2

    def __init__(self, entry):
        super().__init__(entry.runtime_data)
        self._attr_unique_id = f"{entry.unique_id}:storage_free"
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, entry.unique_id)},
            name=entry.title,
            manufacturer="lalmax-nvr",
            model="NVR",
            configuration_url=entry.data[CONF_URL],
        )

    @property
    def available(self):
        data = self.coordinator.data
        return super().available and data["enabled"] and "storage_free_bytes" in data

    @property
    def native_value(self):
        value = self.coordinator.data.get("storage_free_bytes")
        return value if type(value) is int and 0 <= value < 2**63 else None
