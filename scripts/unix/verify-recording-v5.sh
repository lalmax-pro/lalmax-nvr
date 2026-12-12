#!/usr/bin/env bash
# Local #259 gates. Run the engine matrix and wall-clock soak separately.
set -euo pipefail
cd "$(dirname "$0")/../.."
log="$(mktemp)"
trap 'rm -f "$log"' EXIT
tests='TestIssue259PullConsumerPause|TestIssue259PullSourceStall|TestPullReconnectAfterTruncation|TestIssue259JPEGLiveWhileBlocked|TestIssue259JPEGHandoff|TestIssue259JPEGNoLength|TestIssue259JPEGReconnect|TestIssue259JPEGBurst|TestIssue259DefaultCameraMoved|TestSchedulerRepeatedReconcileKeepsOneWriterAndLeavesPublisherAlone|TestSchedulerReplacesTaskWithLatestStreamOwner|TestSchedulerRetriesPendingWriterHandoff|TestTaskManagerNotificationsRemainOrderedAcrossGenerations|TestEventRenewalRejectsLateTimeout|TestIssue259ExternalPlaybackFailsClosed|TestIssue259JTBurst|TestIssue259AACMono|TestIssue259BindingABA|TestIssue259BurstSnapshot|TestIssue259ExclusivePurpose|TestIssue259LiveWhileIndexBlocked|TestIssue259MergeGap|TestIssue259MergeLockRollback|TestIssue259PlaybackPublication|TestIssue259OrderedQueueGap|TestIssue259LiveLossIndependent|TestIssue259PauseDoesNotReplay|TestIssue259PauseSealsIdleQueue|TestIssue259CaptureBeforeQueue|TestIssue259PrerollAndWrap|TestIssue259StreamLease|TestGroupTimingRemuxDecodesRealVideoAndAAC|TestGroupWriterRebindKeepsOwnerAndRetiresOldGeneration|TestGroupWriterPublishesLiveFramesWithoutRecording|TestAdaptiveRTSPTransitionsUseWholeGOPs|TestAdaptiveRTSPSparsePictureHoldsOnSourceClock|TestAppRecordTaskHooksAndEventState|TestMain3RecordTaskSkipAndAdaptiveBranches|TestMergeMJPEGSegments_MultipleSources|TestMergeHour_AppendsPendingToBucket|TestDownloadRecording_Success|TestLockRecording_BlocksDelete|TestG726ContinuousVOD'
go test -count=1 -timeout=3m -v -run "^($tests)$" ./cmd/lalmax-nvr ./internal/{api,recorder,storage,merge,jt808} github.com/q191201771/lalmax/jt1078 | tee "$log"
IFS='|' read -ra names <<<"$tests"
for name in "${names[@]}";do
 grep -q "^--- PASS: $name " "$log" || { echo "Missing PASS: $name" >&2;exit 1; }
done
if grep -q -- '--- SKIP:' "$log";then echo "Skipped acceptance case" >&2;exit 1;fi
echo "Passed: ${#names[@]} top-level #259 checks; local fixtures only."
