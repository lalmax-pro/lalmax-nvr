#!/usr/bin/env bash
# Local media + control acceptance. Never contacts a deployed NVR.
set -euo pipefail
cd "$(dirname "$0")/../.."
for tool in go ffmpeg ffprobe; do command -v "$tool" >/dev/null; done
log="$(mktemp)"
trap 'rm -f "$log"' EXIT
tests='TestRecordingEngineContracts|TestCreateGB28181CameraRollsBackOnBindingConflict|TestCreateGB28181CameraReclaimsLegacyOrphanedBinding|TestLegacyBatchAtomicReplay|TestWebDAVConcurrentBinding|TestS2ResolveOrCreateCamera|TestSyncCamerasFromStorage_MigratesYAMLAndStripsFile|TestIssue74SyncFailuresAndStreamIdentity|TestEmbeddedAudioGate|TestCameraFlowReportsIndependentMediaAndSourceStates|TestStrictFirstFrame|TestStrictAudioAdmission|TestObservationRetirement|TestLossBarrier|TestPinnedRoutes|TestRawProfileOwnership|TestCheckpointGapAndCorruption|TestPullReconnectAfterTruncation|TestPSSequenceGap|TestPSGapDiscardsPartialIDR|TestGBPrivateAudio|TestJTPrivateAudio|TestEmbeddedRawRecording|TestCheckpointSeek|TestRecordingClockLongRun|TestG726ContinuousVOD|TestExternalRecordingMatrix|TestPullGateRequiredAudio|TestPullSwitchAndRetire|TestRejectOrphanIDR|TestRoundTrip|TestG726RTSPArchive|TestExportHistory|TestGroupTimingSignedCTSAndMultiSlice|TestGroupTimingAACClock|TestGroupTimingEnhancedHEVC|TestSFURecordingKeepsFractionalOpusDurations|TestCovH264_G711AudioTrack|TestCovH265_G711AudioTrack|TestRecorderQueueLossWaitsForVideoKeyframe|TestBindingReconcilerUsesLatestCommittedStream|TestBindingAuditRecoversMissedCommitsWhilePaused|TestPlannedWriterRebindPreservesManualPause|TestArchiveRuntimeSerializesIndexPublication|TestArchiveRuntimeRollsBackOnIndexFailure|TestOfflineDeleteRespectsCommittedOwner|TestGBRecordingKeepaliveWithoutViewer|TestUseCasesDoNotImportInfrastructure'
go test -count=1 -timeout=5m -v -run "^($tests)$" github.com/q191201771/lalmax/{jt1078,gb28181/mediaserver,gb28181/mpegps} ./cmd/g726-export ./cmd/lalmax-nvr ./internal/{application,api,camera,config,g726,recorder,storage,webdav} | tee "$log"
IFS='|' read -ra names <<<"$tests"
for name in "${names[@]}";do
 grep -q "^--- PASS: $name " "$log" || { echo "Missing PASS: $name" >&2;exit 1; }
done
if grep -q -- '--- SKIP:' "$log";then echo "Skipped acceptance case" >&2;exit 1;fi
echo "Passed: ${#names[@]} top-level checks; local fixtures only."
