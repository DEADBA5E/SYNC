//go:build !darwin && !linux

package drive

import "os"

func syncDrive(string) error { return nil }

func uncached(*os.File) {}

func dropCompanion(string) {}

func space(string) (free, block int64, err error) { return 0, 0, nil }
