# lalmax-nvr — Camera lifecycle

## Identity and ownership

- In [manager.go](manager.go), `AddCameraWithMetadata` holds the camera lock through persistence and runtime publication. Keep camera creation and its binding in one transaction. See [rollback tests](../storage/db_camera_create_test.go).
- [Camera commands](../application/cameras/service.go) use [binding snapshots](../adapter/cameradeps/port.go). Carry the revision through conditional writes. A stream can move away and return to the same camera between two reads.
- [binding.go](binding.go) publishes committed state and retries local runtime failures. Audit scans are hints. Re-read the binding under the camera lock before changing subscriptions. Check [missed commits](binding_test.go) and [stale revisions](../storage/db_camera_binding_test.go).

## Pull and writer transitions

- Keep network probes and pull startup outside the manager-wide `cm.mu`. Follow the per-camera lifecycle lock and the stream lock in `startMediaPullLocked`. In `transferPullLocked` and `stopOwnedPull`, verify the underlying session before adopting or stopping a pull. A replacement publisher can reuse its name.
- [Manual pause](recording_pause.go) persists per camera. A temporary resume must respect that override across a rebind or reload. [ReconcilePlannedWriter](recording_reconcile.go) checks the current owner before changing disk writes. Test both a failed persistence operation and a successful rebind in [recording_pause_test.go](recording_pause_test.go).

For device discovery and profile selection, follow the [camera workflow](../../.agents/skills/lalmax-nvr-camera/SKILL.md).
