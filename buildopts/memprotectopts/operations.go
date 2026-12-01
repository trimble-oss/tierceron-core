package memprotectopts

import "github.com/trimble-oss/tierceron-core/v2/util/mlock"

// BeginProtectedOperation marks a deployment or other protected-string consumer
// active. On Windows, MemRelease blanks its value immediately but reclamation
// waits until every operation has ended. The returned function must be deferred;
// it is idempotent and returns any cleanup errors. New operations cannot enter
// while idle-time reclamation holds the allocation mutex.
// Strings retained beyond an operation must not be released by that operation.
// On other platforms this is a no-op.
func BeginProtectedOperation() func() error {
	return mlock.BeginProtectedOperation()
}
