// Package memprotectopts provides OS-backed page locking for sensitive strings.
//
// Callers must check every returned error before using or publishing a value.
// A failed lock must reject the affected operation; initialization failure must
// prevent startup in a memonly build. This package does not terminate the process.
//
// Unix initialization locks current and future mappings. Windows initialization
// verifies the API provider, and each value must subsequently be passed to
// MemProtect. Prefer locked-first ingress: obtain protected storage with
// LockedAlloc or LockedReadAll before receiving a secret, and extract fields
// with ExtractLockedStrings so decoders never copy them to unprotected memory.
// Where a secret arrives through third-party code, MemProtect relocates it into
// dedicated locked memory on Windows; callers must retain the replacement and
// must not use it after MemUnprotectAll. Windows erases allocations before
// unlocking; failed unlocks or frees are retained for a later retry. Equal
// values deduplicate into one refcounted allocation; MemRelease drops an
// owner and frees at zero when no protected operation is active. Deployments
// must call BeginProtectedOperation before using protected strings and defer
// its returned function until all their consumers finish. Release per-operation
// values with MemRelease or ReleaseStringValues before ending the operation;
// the last operation reclaims pending values while blocking new deployments.
// Retained configuration and cached values must not be released. Relocation
// leaves the unlocked source bytes behind: use MemProtectMove to erase them
// when the caller exclusively owns the value's backing memory (never for
// shared strings, substrings of shared data, or literals).
// Memonly callers must protect token ingress, refresh, and derived
// authorization strings with MemProtect. String assignments and substrings share
// backing storage; concatenation, decoding, and cloning require a new lock.
//
// MemUnprotectAll is a process-wide lifecycle operation, not per-request cleanup.
// Do not call it while another operation still relies on locked values.
// Windows rejects it while any protected operation is active.
// Locking prevents paging; it does not encrypt, erase, or lock other copies.
package memprotectopts
