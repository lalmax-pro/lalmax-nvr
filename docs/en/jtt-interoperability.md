# JT/T 808 and JT/T 1078 interoperability

The run used four synthetic terminals in two external simulator processes. The external peer is the official CLI from [WuSim v0.2.0](https://github.com/xiaowu-iot/wusim/releases/tag/v0.2.0). Tests use loopback, temporary configuration, synthetic SIMs and sample media; no vehicle or production instance is involved.

| Path | Verified with the external simulator |
| --- | --- |
| JT/T 808 | Mixed 2011, 2013 and 2019 registration and authentication; a Chinese license plate; position and heartbeat replies; 2019 UTC time query; media capabilities; reassembly of a fragmented resource list with 68 recordings across four channels |
| JT/T 1078 (TCP) | Live start/stop (`0x9101/0x9102`) with a 6-byte BCD SIM, playback (`0x9201/0x9202`) with a 10-byte BCD SIM, and two-way talk (verified simulator echo). Live and playback produced FLV via the lal publish hook; FFprobe checked both tracks and FFmpeg decoded H.264 at 480×270 and 8 kHz mono G.711A. The recognized device header is removed to yield 320 samples per audio packet. After a stop command, the test verified that publishing permission was revoked and the media session closed. |

The repository's separate Go simulator covers UDP, 6/10-byte SIM headers and rejection of unauthorized media. The external WuSim run did not cover UDP, physical terminals, H.265, AAC, PTZ, FTP uploads, on-disk NVR recording or HTTP playback.

## Rerun

Use JDK 21+, FFmpeg/FFprobe, and the official WuSim Core JAR. The JAR used for this run has SHA-256 `e77db2be6ebb740c9ecb675f1e1f04d211ea67839f8c9d23e07f2d22b196cde7`. From the repository root:

```sh
WUSIM_JAR=/absolute/path/to/wusim-core.jar \
  go test -race -tags wusim -count=1 -v ./internal/jt808 -run '^TestWuSimInterop$'
go test -race ./internal/jt808 ./tools/jtsim
go -C third/lalmax test -race ./jt1078
```

Ordinary Go test runs do not include this case. When explicitly run with `-tags wusim`, it fails if `WUSIM_JAR` is unset or the JAR checksum does not match.
