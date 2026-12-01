package upgrade

import "testing"

func TestRecordingDiskReserve(t *testing.T) {
	for _, tc := range []struct {
		name      string
		total     uint64
		threshold int
		want      uint64
	}{
		{"default readiness", 1000, 0, 51},
		{"cleanup starts first", 1000, 80, 191},
		{"readiness starts first", 1000, 98, 51},
		{"fractional free space", 101, 80, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecordingDiskReserve(tc.total, tc.threshold); got != tc.want {
				t.Fatalf("RecordingDiskReserve(%d, %d) = %d, want %d", tc.total, tc.threshold, got, tc.want)
			}
		})
	}
}
