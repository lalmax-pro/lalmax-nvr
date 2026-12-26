"""Add and remove per-entry AI detection categories in Home Assistant."""

from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest

from custom_components.lalmax_nvr import binary_sensor
from custom_components.lalmax_nvr.config_flow import NVRConfigFlow

ACCOUNT = {"url": "http://nvr", "username": "viewer", "password": "test"}


@pytest.fixture
def flow():
    config = NVRConfigFlow()
    config.context = {"source": "user"}
    config.flow_id = "test"
    config.hass = Mock()
    config.async_set_unique_id = AsyncMock()
    config._abort_if_unique_id_configured = Mock()
    config.async_create_entry = lambda **kwargs: kwargs
    with (
        patch("custom_components.lalmax_nvr.config_flow.async_get_clientsession"),
        patch("custom_components.lalmax_nvr.config_flow.NVRClient") as client,
    ):
        client.return_value.catalog = AsyncMock(return_value={"instance_id": "nvr"})
        yield config


@pytest.mark.asyncio
async def test_set_and_clear_ai_labels(flow):
    form = await flow.async_step_user()
    data = form["data_schema"](
        {**ACCOUNT, "detection_labels": [" Dog ", "dog", "CAR", "猫", "person"]}
    )
    result = await flow.async_step_user(data)
    assert result["data"]["detection_labels"] == ["dog", "car", "猫"]
    flow._get_reconfigure_entry = lambda: SimpleNamespace(data=result["data"])
    flow._abort_if_unique_id_mismatch = Mock()
    flow.async_update_reload_and_abort = lambda entry, data: data
    form = await flow.async_step_reconfigure()
    defaults = form["data_schema"]({"password": "test"})
    assert defaults["detection_labels"] == ["dog", "car", "猫"]
    updated = await flow.async_step_reconfigure({**defaults, "detection_labels": []})
    assert updated["detection_labels"] == []


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "labels", [[" "], ["a\nb"], ["猫" * 22], [str(i) for i in range(33)]]
)
async def test_reject_invalid_ai_labels(flow, labels):
    result = await flow.async_step_user({**ACCOUNT, "detection_labels": labels})
    assert result["errors"]["detection_labels"] == "invalid_detection_labels"


@pytest.mark.asyncio
async def test_custom_ai_labels_are_scoped_and_not_replayed():
    entry = Mock(
        unique_id="nvr", entry_id="entry", data={"detection_labels": ["dog", "car"]}
    )
    coordinator = entry.runtime_data
    coordinator.data = {"events_available": True, "streams": {"door": {"name": "Door"}}}
    coordinator.last_update_success = coordinator.events_connected = True
    entities = []
    with patch("homeassistant.helpers.entity_registry.async_get") as registry:
        registry.return_value.entities.get_entries_for_config_entry_id.return_value = [
            SimpleNamespace(
                domain="binary_sensor",
                platform="lalmax_nvr",
                unique_id="nvr:door:ai_label.cat",
                entity_id="binary_sensor.cat",
            ),
            SimpleNamespace(
                domain="binary_sensor",
                platform="lalmax_nvr",
                unique_id="nvr:door:person",
                entity_id="binary_sensor.person",
            ),
        ]
        await binary_sensor.async_setup_entry(Mock(), entry, entities.extend)
        registry.return_value.async_remove.assert_called_once_with("binary_sensor.cat")
    sensors = {sensor.unique_id: sensor for sensor in entities}
    assert set(sensors) == {
        f"nvr:door:{name}"
        for name in ("motion", "vehicle", "person", "ai_label.dog", "ai_label.car")
    }
    dog = sensors["nvr:door:ai_label.dog"]
    event = {"stream_id": "door", "type": "ai_intrusion", "labels": ["car"]}
    with patch.object(binary_sensor, "async_call_later") as later:
        for entity in sensors.values():
            entity.hass = Mock()
            entity.async_write_ha_state = Mock()
            entity._handle_event({**event, "replayed": True})
            assert not entity.is_on
            entity._handle_event({**event, "stream_id": "other"})
            assert not entity.is_on
            entity._handle_event(event)
        assert {k for k, v in sensors.items() if v.is_on} == {
            "nvr:door:vehicle",
            "nvr:door:ai_label.car",
        }
        dog._handle_event({**event, "type": "ai_detection", "labels": ["dog"]})
        assert dog.is_on
        later.call_args.args[2]()
        assert not dog.is_on


@pytest.mark.asyncio
async def test_hold_time_form_validates_seconds(flow):
    form = await flow.async_step_user()
    assert form["data_schema"](ACCOUNT)["detection_hold_seconds"] == 60
    for seconds in (1, 95, 3600):
        data = form["data_schema"]({**ACCOUNT, "detection_hold_seconds": seconds})
        saved = await flow.async_step_user(data)
        assert saved["data"]["detection_hold_seconds"] == seconds
    for seconds in (0, 1.5, 3601):
        result = await flow.async_step_user(
            {**ACCOUNT, "detection_hold_seconds": seconds}
        )
        assert (
            result["errors"]["detection_hold_seconds"]
            == "invalid_detection_hold_seconds"
        )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "settings,expected", [({}, 60), ({"detection_hold_seconds": 7}, 7)]
)
async def test_hold_time_on_repeated_motion(settings, expected):
    entry = Mock(unique_id="nvr", data=settings)
    coordinator = entry.runtime_data
    coordinator.data = {"events_available": True, "streams": {"garden": {}}}
    coordinator.last_update_success = coordinator.events_connected = True
    entities = []
    with patch("homeassistant.helpers.entity_registry.async_get") as registry:
        registry.return_value.entities.get_entries_for_config_entry_id.return_value = []
        await binary_sensor.async_setup_entry(Mock(), entry, entities.extend)
    motion = next(
        sensor for sensor in entities if sensor.unique_id == "nvr:garden:motion"
    )
    motion.hass = Mock()
    motion.async_write_ha_state = Mock()
    event = {"stream_id": "garden", "type": "motion", "labels": []}
    with patch.object(binary_sensor, "async_call_later") as later:
        motion._handle_event(event)
        assert motion.is_on
        assert later.call_args.args[1].total_seconds() == expected
        motion._handle_event({**event, "replayed": True})
        assert later.call_count == 1
        motion._handle_event(event)
        later.return_value.assert_called_once_with()
        assert later.call_count == 2
        later.call_args.args[2]()
        assert not motion.is_on
