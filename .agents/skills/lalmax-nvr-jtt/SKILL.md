---
name: lalmax-nvr-jtt
description: Trace JT/T 808 terminal signaling and JT/T 1078 media ingestion in lalmax-nvr. 适用于车机注册鉴权、直播应答后无画面、历史回放串流、TCP/UDP 收流和语音下行问题。
---

# Trace a terminal command into media

Use a synthetic or masked SIM, channel, transport and purpose. Correlate
the command sequence, terminal reply, publication grant and first accepted
media packet. Keep the terminal's wire SIM width separate from its normalized
stream name.

## Locate the first missing result

- **No command response.** Trace [HTTP dispatch](../../../internal/api/handlers_jt808.go) into [the signaling server](../../../internal/jt808/server.go). Verify the authenticated session, command ID and sequence. Check the media IP and selected TCP or UDP port advertised to the terminal. The signaling socket and media receiver are independent.
- **Reply received, no publication.** Compare live `0x9101` with playback `0x9201`. [PublicationGrant](../../../internal/jt808/commands.go) returns a destination and grant lifetime. Live uses `SIM_channel` and playback uses `jt-playback-SIM_channel`. The same channel cannot hold both purposes at once. Check [App wiring](../../../cmd/lalmax-nvr/main.go) for playback being disabled when the receiver cannot isolate it.
- **Wrong purpose after reconnect.** Check grant revocation, failed-command rollback and the receiver's [TCP and UDP handling](../../../third/lalmax/jt1078/server.go). A repeated destination name can have a new grant lifetime. Exercise queued old packets and a second channel sharing the connection.
- **Packets arrive but playback stalls.** Check [packet decoding](../../../third/lalmax/jt1078/packet.go), sequence gaps, frame assembly and codec support. For downlink, trace [the current TCP connection](../../../third/lalmax/jt1078/stream.go). UDP ingest has no return path for this operation.

## Local simulator checks

```sh
go test ./internal/api -run 'Test(JT808|Issue74JT808)'
go test ./cmd/lalmax-nvr -run 'Test(Issue259JTHTTP|AppStartReturnsJT808ListenError)'
go test -race ./internal/jt808 ./tools/jtsim
go -C third/lalmax test -race ./jt1078
```

These tests use local sockets. For external simulator verification, see
[the interoperability procedure](../../../docs/zh/jtt-interoperability.md).
Report the actual transport, codec and observation point tested.
