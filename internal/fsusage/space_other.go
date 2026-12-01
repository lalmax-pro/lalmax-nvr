//go:build !linux && !darwin

package fsusage

import (
	"errors"
	"os"
)

var errUnsupported = errors.New("required OTA filesystem operations are unsupported on this platform")

func MeasurePath(string) (Space, error) { return Space{}, errUnsupported }

func MeasureFile(*os.File) (Space, error) { return Space{}, errUnsupported }
