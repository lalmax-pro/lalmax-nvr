# lalmax-nvr — WebDAV

## Mount and methods

- [Router assembly](../../cmd/lalmax-nvr/app_http.go) supplies the prefix, auth middleware and read/write setting. Keep Chi method registration aligned with the [handler](server.go). Test the mounted path and the handler's cleaned prefix check.
- GET, HEAD, OPTIONS and PROPFIND are available in read-only mode. Preserve the write gate for PUT and other mutating methods. Only PUT enters the recording registration hook.

## After PUT

Check the underlying response status before registration. For 200, 201 or
204, validate the relative path under the storage root and stat the file.
The response may already be committed if a subsequent step fails.

`resolveOrCreateCamera` matches the first relative path component by name.
Ambiguous matches stop registration. When creating a camera, preserve the
camera and stream binding. The initial recording uses the relative path,
file size and modification time for both timestamps.

Exercise [concurrent binding and insert failures](s2_webdav_coverage_test.go)
and [read-only behavior](server_test.go). See the
[file transfer workflow](../../.agents/skills/lalmax-nvr-file-transfer/SKILL.md).
