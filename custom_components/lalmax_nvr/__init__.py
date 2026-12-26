"""Home Assistant integration for published lalmax-nvr streams."""

from homeassistant.components.camera import async_register_webrtc_provider
from homeassistant.const import CONF_PASSWORD, CONF_URL, CONF_USERNAME, Platform
from homeassistant.helpers import config_validation as cv
from homeassistant.helpers.aiohttp_client import async_get_clientsession

from .api import NVRClient
from .const import DOMAIN
from .coordinator import NVRCoordinator, event_store
from .webrtc import NVRWebRTCProvider

CONFIG_SCHEMA = cv.config_entry_only_config_schema(DOMAIN)
PLATFORMS = [
    Platform.CAMERA,
    Platform.EVENT,
    Platform.BINARY_SENSOR,
    Platform.BUTTON,
    Platform.SENSOR,
]


async def async_setup(hass, config):
    """Register authenticated media views for all NVR instances."""
    from .event_media import NVREventMediaView
    from .media_source import NVRRecordingView
    from .talk import async_register_talk

    hass.http.register_view(NVREventMediaView())
    await async_register_talk(hass)
    hass.http.register_view(NVRRecordingView())
    return True


async def async_setup_entry(hass, entry) -> bool:
    """Validate availability before forwarding the camera platform."""
    client = NVRClient(
        async_get_clientsession(hass),
        entry.data[CONF_URL],
        entry.data[CONF_USERNAME],
        entry.data[CONF_PASSWORD],
    )
    coordinator = NVRCoordinator(hass, entry, client)
    await coordinator.async_config_entry_first_refresh()
    coordinator.webrtc = NVRWebRTCProvider(coordinator)
    entry.runtime_data = coordinator
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    entry.async_on_unload(async_register_webrtc_provider(hass, coordinator.webrtc))
    coordinator.async_start_events()
    return True


async def async_unload_entry(hass, entry) -> bool:
    """Unload cameras and their catalog listeners."""
    if not await hass.config_entries.async_unload_platforms(entry, PLATFORMS):
        return False
    await entry.runtime_data.async_shutdown()
    return True


async def async_remove_entry(hass, entry):
    """Discard the checkpoint when this NVR is removed."""
    await event_store(hass, entry).async_remove()


async def async_remove_config_entry_device(hass, entry, device) -> bool:
    """Allow HA to clean up devices only after their publication is withdrawn."""
    current = entry.runtime_data.data["streams"]
    identifiers = {(DOMAIN, f"{entry.unique_id}:{sid}") for sid in current}
    identifiers.add((DOMAIN, entry.unique_id))
    return not bool(device.identifiers & identifiers)
