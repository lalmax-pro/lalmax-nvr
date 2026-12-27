# lalmax-nvr — HomeKit bridge

## Preserve bridge identity

- [Manager.update](manager.go) serializes accessory edits with [pairing writes](store.go). Persist the replacement record before retiring the old store and stopping HAP. On save failure leave the old bridge usable and close any newly reserved listener.
- Keep the accessory ID bound to the original app and stream. A no-op save should keep sessions alive. Exercise disable, delete and restart with the [membership tests](manager_test.go). Use a temporary database for bridge lifecycle tests.
- [Revocation](security.go) distinguishes an individual controller from the last administrator. Preserve explicit reset confirmation and redacted audit identifiers. Keep setup data out of general status responses.

## Preview ownership

[Negotiation](negotiation.go) ties each slot to its controller and current
session. A stale timeout must leave a replacement session intact. Check
[concurrent streams and disconnects](negotiation_test.go) when changing locks.

In [sendMedia](sender.go), a frame gap resets H.264 startup. Resume on a
keyframe and gate Opus on video startup. Keep the 90 kHz video and 48 kHz
audio clocks separate. Test suspension and cancellation in [sender tests](sender_test.go).

See the [HomeKit workflow](../../.agents/skills/lalmax-nvr-homekit/SKILL.md)
for API, media subscription and dashboard checks.
