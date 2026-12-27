---
name: lalmax-nvr-deploy
description: Diagnose lalmax-nvr binary and Docker deployments, stale embedded UI, config relocation, bind failures and readiness checks. 适用于启动失败、升级后页面没变、配置或录像目录不对、容器健康但服务不可用。
---

# Diagnose the running installation

Identify the launcher, actual executable or image, host and container paths,
HTTP listener and last successful startup stage. Use existing logs and
read-only observations first. Redact credentials, stream URLs and tokens.

## Resolve the effective configuration

- **Direct binary.** [main.go](../../../cmd/lalmax-nvr/main.go) resolves the supplied `-config` path through a sibling `.target` marker when its target exists. Check the resulting file and its matching `.encryption-key` path. A missing configuration can trigger automatic initialization. Preserve the original files before reproducing setup.
- **Unix scripts.** [env.sh](../../../scripts/unix/env.sh) derives `CONFIG_FILE`, `DATA_DIR` and `BIN_PATH`. Both `run.sh` and `start.sh` call `ensure_config`, which can rewrite `root_dir` in the launcher config before Go follows the marker. The PID lookup can fall back to the listener on the configured port. Verify the executable before relying on that PID.
- **Docker.** Compare the host mount with [Compose](../../../docker-compose.yml), the image's [default config argument](../../../Dockerfile) and [entrypoint](../../../docker-entrypoint.sh). Changing `NVR_DATA_DIR` alone leaves the default argument pointing at `/data/lalmax-nvr.yaml`. Check UID/GID and volume ownership. The root entrypoint can recursively change permissions on startup.

## Isolate the failing stage

- **Failed before serving.** Check config validation, database open, storage access and port binding in [NewApp](../../../cmd/lalmax-nvr/main.go) and [App.Run](../../../cmd/lalmax-nvr/app_lifecycle.go). Preserve the first error and distinguish it from cleanup failures.
- **Healthy container, unavailable service.** The image health command calls `/api/health` on localhost port 9090 by default. On the actual HTTP listener compare [liveness, readiness and authenticated details](../../../internal/api/handlers_system.go). `/api/readyz` checks DB ping, disk usage below 95%, fewer than 5000 goroutines and embedded media readiness. External media and individual streams need separate checks.
- **UI still old.** Check whether the browser is using Vite or the binary's embedded assets. [The complete build](../../../scripts/README.md) refreshes assets before compiling the binary. Unix start scripts reuse an existing executable. Verify which build is actually serving traffic.
- **Only playback fails.** Compare the specific protocol's advertised address and mapped transport with the viewer's network. For ICE and first-frame failures use [the WebRTC workflow](../lalmax-nvr-webrtc/SKILL.md).

## Local regression checks

```sh
go test ./cmd/lalmax-nvr -run 'Test(ResolveConfigPath|DockerStorageDir|RunHTTPBindError|RunCanceledParent|ConstructionRollback|NewAppFailsWhenStorage|StartFailsOnOccupiedHTTP)'
go test ./internal/api -run 'Test(Readyz|HandleSetup_SelectedDataDirectory)'
```

These tests use local fixtures. Report deployed health separately and
distinguish any proposed restart or migration from actions actually performed.
