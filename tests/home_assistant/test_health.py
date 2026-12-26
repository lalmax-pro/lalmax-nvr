"""Exercise catalog diagnostics without connecting the event stream."""

from types import SimpleNamespace
from unittest.mock import Mock, patch

import pytest
from homeassistant.components.binary_sensor import BinarySensorDeviceClass
from homeassistant.const import Platform, UnitOfInformation

from custom_components.lalmax_nvr import (
    PLATFORMS,
    async_remove_config_entry_device,
    binary_sensor,
    sensor,
)


@pytest.mark.asyncio
async def test_catalog_health_entities():
    assert Platform.SENSOR in PLATFORMS
    recording = {"active": False, "problem": True, "plan_enabled": True}
    data = {
        "enabled": True,
        "storage_free_bytes": 0,
        "streams": {"gate": {"active": False, "recording": recording}},
    }
    coordinator = SimpleNamespace(
        data=data,
        last_update_success=True,
        events_connected=False,
        async_add_listener=Mock(),
    )
    entry = SimpleNamespace(
        entry_id="entry",
        unique_id="nvr",
        title="Home",
        data={"url": "https://nvr.test"},
        runtime_data=coordinator,
        async_on_unload=Mock(),
    )
    added = []
    await sensor.async_setup_entry(None, entry, added.extend)
    with patch("custom_components.lalmax_nvr.push_entity.er.async_get"):
        await binary_sensor.async_setup_entry(None, entry, added.extend)
    disk, *sensors = added
    assert disk.available and disk.native_value == 0
    assert disk.native_unit_of_measurement == UnitOfInformation.BYTES
    assert not await async_remove_config_entry_device(
        None, entry, SimpleNamespace(identifiers=disk.device_info["identifiers"])
    )
    state = {entity.translation_key: entity for entity in sensors}
    assert len(sensors) == 3
    assert all(entity.available for entity in sensors)
    assert state["recording_active"].is_on is False
    assert state["recording_problem"].is_on is True
    assert state["recording_problem"].device_class == BinarySensorDeviceClass.PROBLEM
    assert state["recording_plan_enabled"].is_on is True

    recording.update(active=True, problem=False, plan_enabled=False)
    assert state["recording_active"].is_on is True
    assert state["recording_problem"].is_on is False
    assert state["recording_plan_enabled"].is_on is False
    coordinator.last_update_success = False
    assert not any(entity.available for entity in added)
    coordinator.last_update_success = True

    for value in [None, -1, True, "20", 2**63]:
        data["storage_free_bytes"] = value
        assert disk.native_value is None
    recording.update(active=None, problem="false", plan_enabled=1)
    assert all(entity.is_on is None for entity in sensors)
    data["streams"].clear()
    assert not any(entity.available for entity in sensors)
    assert disk.available
    data["enabled"] = False
    assert not disk.available
