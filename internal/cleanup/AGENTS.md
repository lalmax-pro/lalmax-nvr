# lalmax-nvr — Storage cleanup

## Preserve recoverability

- [RunOnce](cleanup.go) attempts pending index recovery first. A failed phase can leave later phases running. Test partial success and inspect both returned errors and logged failures.
- Keep selection in [storage queries](../storage/db_recording.go). Test end times on either side of the UTC cutoff, locked and unfinished rows, and separate archive retention. Check remaining rows before removing an empty archive group.
- Remove the file before the index. An already missing file permits index removal. Other file errors retain the row. If index deletion fails after removal, the next pass must be able to finish.
- Keep disk cleanup bounded when the oldest candidates fail. Avoid retrying a failed ID within the same disk pass. Preserve cancellation and the rotating camera cursor for orphan checks. A missing SQL row alone never authorizes deletion of a final file.

Use temporary files and a disposable database as in [cleanup tests](cleanup_test.go).
See the [cleanup workflow](../../.agents/skills/lalmax-nvr-cleanup/SKILL.md)
for retention, disk pressure and repair checks.
