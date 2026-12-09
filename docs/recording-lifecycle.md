# Recording and service lifecycle

The HTTP listener, application runtime, media engine and database still run
in one process. No protocol ports or database migrations are required for
this change.

## Finalizing a recording

1. Finish and close the temporary media without emitting a completion event.
2. Write a pending index record containing the exact metadata, then publish the
   finalized media and write its database index.
3. Publish the live completion notification only after indexing succeeds.

Pending index records live under `.recording-index` in the recording volume.
Startup recovery runs before clearing old temporary files; the cleanup loop
also retries pending indexes. During a database outage, a playable but
unindexed file can be temporarily absent from the Web timeline. The pending
record and media files are needed for recovery; back them up together. The
periodic orphan scan now reports unindexed final media instead of deleting it.
Configured retention and disk-threshold deletion still apply to indexed
recordings.

Live event queues remain best effort. The recorder, AI and MQTT history
subscriptions no longer share one buffer, and
`lalmax_nvr_event_deliveries_dropped_total` tracks dropped deliveries. Index
recovery does not replay transient notifications. The event archive is not a
durable queue.

## Starting and applying changes

`App.Run(ctx)` reserves the HTTP listener before starting runtime workers.
The command handles system signals and hands cancellation into the
application. Failed construction rolls back resources acquired so far; failed
start and shutdown timeouts are returned to the caller.

GB28181 changes pass a full configuration snapshot to the runtime. A failed
listener replacement restores the last working configuration when possible.
If persisting a successfully applied configuration fails, the settings API
tries to restore the previous runtime configuration and reports a failure.
Existing SIP sessions may reconnect when an old listener must be rebuilt.

The HTTP mounting code is separate from media service wiring. Transcoding,
IPTV and Emby still share the existing media and storage implementations.
