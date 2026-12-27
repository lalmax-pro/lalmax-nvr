---
name: lalmax-nvr-file-transfer
description: Diagnose FTP uploads, WebDAV mounts, camera binding and recording registration. 适用于 FTP 上传完成却找不到录像、WebDAV 挂载或写入失败、目录与摄像头关联异常。
---

# Trace a file from transfer to recording

Use a temporary root, a disposable database and synthetic files. Compare
protocol, relative path, transfer result, resolved camera and recording row.
A successful transfer can still have a failed index insert.

## Follow the protocol

- **FTP.** Check [server construction](../../../cmd/lalmax-nvr/main.go), enabled flag, control port and passive range. [The driver](../../../internal/ftp/server.go) uses the configured account and expects `/<camera_id>/<filename>`. It generates a new basename from the ID and millisecond timestamp. Look for the generated path and verify the transfer was closed before querying the index.
- **WebDAV.** Check [Chi mounting](../../../cmd/lalmax-nvr/app_http.go), method registration, configured prefix and auth middleware. A successful PROPFIND does not imply write access. Verify `ReadWrite` before following a PUT through [the handler](../../../internal/webdav/server.go).
- **Wrong camera.** FTP uses a camera ID. WebDAV uses the first relative path component as a camera name. Check for duplicate names before examining camera creation and binding. Compare the saved relative path with the actual file.
- **File present but missing row.** Check DB availability, post-transfer logs, path validation and insert errors. Compare file size and timestamp semantics across protocols. WebDAV initially records zero duration. Use the [recording workflow](../lalmax-nvr-recording/SKILL.md) for later indexing issues.

For path or write changes, verify read-only behavior and test both successful
and failed inserts without touching the live recording tree.

## Focused checks

```sh
go test ./internal/ftp ./internal/webdav
go test ./internal/storage -run 'TestValidatePath_'
```
