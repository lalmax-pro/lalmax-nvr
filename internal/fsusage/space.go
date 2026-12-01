package fsusage

// PoolID groups paths that consume capacity from the same filesystem.
type PoolID struct {
	Device    uint64
	BtrfsFSID [16]byte
}

// Space describes the capacity and available bytes measured at a path.
type Space struct {
	Pool                        PoolID
	Total, Available, BlockSize uint64
	ReadOnly                    bool
}
