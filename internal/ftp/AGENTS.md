# lalmax-nvr — FTP

## File operations

- [AuthUser](server.go) rejects empty credentials and prefers the configured password hash. The service supports plain FTP. Use synthetic credentials for local tests.
- Preserve slash normalization, parent-segment rejection and [storage path validation](../storage/pathutil.go) in `resolvePath`. Check both paths on rename. Uploads use a separate path parser in `handleUpload`, so exercise both entry points.
- Keep download seek handling separate from upload naming. Uploads require two path components after normalization. The camera ID and extension survive, and a missing extension defaults to `.dat`.

## Recording registration

`uploadFileTransfer` counts bytes written. Close the file before inserting
the recording. The row uses the generated path and transfer start and end
times. An insert failure is logged after a successful close. Assert the file
and row separately in [transfer tests](server_test.go).

Use [driver tests](server_safety_test.go) with a temporary root. See the
[file transfer workflow](../../.agents/skills/lalmax-nvr-file-transfer/SKILL.md)
for differences from WebDAV.
