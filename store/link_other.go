//go:build !unix

package store

import "os"

func linkCount(os.FileInfo) (uint64, bool) { return 0, false }
