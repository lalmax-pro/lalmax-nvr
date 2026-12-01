package upgrade

// RecordingDiskReserve returns the available bytes that must remain after an
// OTA write. Readiness fails at 95% usage and disk cleanup starts when the
// integer usage percentage exceeds the configured threshold.
func RecordingDiskReserve(total uint64, cleanupThreshold int) uint64 {
	limit := 95
	if cleanupThreshold > 0 && cleanupThreshold < limit {
		limit = cleanupThreshold + 1
	}
	freePercent := uint64(100 - limit)
	return total/100*freePercent + total%100*freePercent/100 + 1
}
