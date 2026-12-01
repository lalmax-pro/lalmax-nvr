// Package otaprobe defines the private protocol between NVR and its updater.
package otaprobe

import "time"

const ShutdownReceipt = "shutdown-receipt.json"

type Status struct {
	Version         string    `json:"version"`
	Commit          string    `json:"commit"`
	InvocationID    string    `json:"invocation_id"`
	PID             int       `json:"pid"`
	Schema          int       `json:"schema"`
	Config          string    `json:"config"`
	DataDir         string    `json:"data_dir"`
	Database        string    `json:"database"`
	Media           string    `json:"media"`
	MediaConfig     string    `json:"media_config"`
	EncryptionKey   string    `json:"encryption_key"`
	StartedAt       time.Time `json:"started_at"`
	Ready           bool      `json:"ready"`
	StorageWritable bool      `json:"storage_writable"`
	Maintenance     bool      `json:"maintenance"`
	Trial           bool      `json:"trial"`
	MediaProbeReady bool      `json:"media_probe_ready"`

	DatabaseTransition bool `json:"database_transition,omitempty"`
}

type StopRequest struct {
	InvocationID string `json:"invocation_id"`
	TaskID       string `json:"task_id"`
}

type Recording struct {
	StreamID       string    `json:"stream_id"`
	RecordingID    string    `json:"recording_id"`
	StartedAt      time.Time `json:"started_at,omitzero"`
	EndedAt        time.Time `json:"ended_at"`
	SegmentSeconds int       `json:"segment_seconds"`
}

type Baseline struct {
	CapturedAt time.Time   `json:"captured_at"`
	Streams    []Recording `json:"streams"`
}

type Receipt struct {
	TaskID       string    `json:"task_id"`
	InvocationID string    `json:"invocation_id"`
	PID          int       `json:"pid"`
	CompletedAt  time.Time `json:"completed_at"`
}

type VerifyRequest struct {
	After   time.Time   `json:"after"`
	Streams []Recording `json:"streams"`
}

type VerifyResult struct {
	Recordings []Recording `json:"recordings"`
	Pending    []string    `json:"pending"`
	Skipped    []string    `json:"skipped"`
}
