# SIP route recovery after NVR restart

Authenticated REGISTER now persists `registered_transport` separately from
the in-memory SIP route. Database reload does not mark a route ready. An
existing UDP registration is reused only after a positive UDP keepalive from
the same registered IP **and port**. A changed endpoint or a legacy row with
no recorded UDP transport needs a fresh authenticated REGISTER. Keepalive
alone cannot enroll a device or change its recorded transport.

TCP uses the existing historical same-IP TCP heartbeat recovery path. A
persisted UDP registration cannot be replaced through that TCP path. Legacy
TCP behavior is unchanged so existing TCP deployments are not stranded.

The migration adds an empty-default column without rewriting the historical
registration data. Existing rows are populated by the next successful
non-unregister REGISTER. Online heartbeat state is distinct from route
readiness. Logs distinguish route recovery from pre-INVITE route rejection.
