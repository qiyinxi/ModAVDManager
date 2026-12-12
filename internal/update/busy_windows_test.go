//go:build windows

package update

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"modavd/internal/root"
)

// Windows gives these two errors for a rename or an open of a file that another process has open without delete
// sharing. On a CI machine that is most often a scanner looking at an exe the test has just written, started or killed:
// it lets go within moments, so the test's own renames and opens are repeated for a while instead of failing the test
// (ModAVD/ModAVD#403).
func transientBusy(err error) bool {
	return errors.Is(err, errorSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

const (
	// busyRetryTotal is only an upper bound of "nothing is stuck", not the time the other process is expected to take.
	busyRetryTotal = 10 * time.Second
	busyRetryEvery = 50 * time.Millisecond
)

// retryBusy runs fn until it succeeds, fails with something that is not a transient busy error, or still meets one after
// busyRetryTotal; the last error is returned. Only for what the test itself does to a file it expects to succeed.
func retryBusy(fn func() error) error {
	deadline := time.Now().Add(busyRetryTotal)
	for {
		err := fn()
		if err == nil || !transientBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(busyRetryEvery)
	}
}

// longerReplaceRetry makes the product's own retry of a directory or file rename (3 s) last busyRetryTotal for the rest
// of the test. For installs that follow the exit of a process that ran from the SDK directory: the swap is expected to
// succeed, and a scanner that still holds the exited process's image only delays it. An install that is meant to be
// refused must not call it, or the refusal waits as long.
func longerReplaceRetry(t *testing.T) {
	t.Helper()
	t.Cleanup(root.SetReplaceRetryForTest(busyRetryTotal))
}
