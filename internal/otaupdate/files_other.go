//go:build !linux && !darwin

package otaupdate

import (
	"errors"
	"os"
)

var errUnsupportedPlatform = errors.New("required OTA filesystem operations are unsupported on this platform")

func statMetadata(os.FileInfo) (ownership, uint64, uint64, error) {
	return ownership{}, 0, 0, errUnsupportedPlatform
}

func filesystemSpace(string) (uint64, uint64, uint64, error) { return 0, 0, 0, errUnsupportedPlatform }

func openRegular(string) (*os.File, error) { return nil, errUnsupportedPlatform }

func acquireLock(string, bool) (*os.File, error) { return nil, errUnsupportedPlatform }
