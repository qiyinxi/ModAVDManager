//go:build !windows

package emu

import "os"

// The data prefetch is Windows only (dataprefetch.go).
const dataPrefetchSupported = false

func openForPrefetch(path string) (*os.File, error) { return os.Open(path) }

func beginBackgroundIO() func() { return func() {} }
