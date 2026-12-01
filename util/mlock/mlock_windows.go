//go:build windows

package mlock

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"os"
	"unsafe"

	"github.com/trimble-oss/tierceron-core/v2/internal/memtrace"
	"golang.org/x/sys/windows"
)

const workingSetHeadroom = 16 * 1024 * 1024

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	getProcessWorkingSetSize = kernel32.NewProc("GetProcessWorkingSetSize")
	setProcessWorkingSetSize = kernel32.NewProc("SetProcessWorkingSetSize")
)

type allocation struct {
	size   uintptr
	locked bool
	// length is the protected value's byte count for content deduplication;
	// it is zero for general-purpose buffers, which are never deduplicated.
	length uintptr
	// refs counts protected owners of a value allocation. Deduplication adds
	// owners; Mlock2Release removes them and schedules reclamation at zero.
	refs           int
	pendingRelease bool
}

type memoryLocker struct {
	mu          operationLifetime
	allocations map[uintptr]allocation
	pageSize    uintptr
	allocated   uintptr
	ensureQuota func(uintptr) error
	alloc       func(uintptr) (uintptr, error)
	free        func(uintptr) error
	lock        func(uintptr, uintptr) error
	unlock      func(uintptr, uintptr) error
}

var lockedMemory = memoryLocker{
	allocations: make(map[uintptr]allocation),
	pageSize:    uintptr(os.Getpagesize()),
	ensureQuota: ensureWorkingSet,
	alloc: func(size uintptr) (uintptr, error) {
		return windows.VirtualAlloc(0, size, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE)
	},
	free: func(address uintptr) error {
		return windows.VirtualFree(address, 0, windows.MEM_RELEASE)
	},
	lock:   windows.VirtualLock,
	unlock: windows.VirtualUnlock,
}

func ensureWorkingSet(needed uintptr) error {
	memtrace.Printf("ensureWorkingSet: account for working-set headroom")
	if needed > ^uintptr(0)-workingSetHeadroom {
		return errors.New("locked memory working set size overflows")
	}
	required := needed + workingSetHeadroom
	handle := windows.CurrentProcess()
	var minimum, maximum uintptr
	memtrace.Printf("ensureWorkingSet: call GetProcessWorkingSetSize")
	result, _, err := getProcessWorkingSetSize.Call(uintptr(handle), uintptr(unsafe.Pointer(&minimum)), uintptr(unsafe.Pointer(&maximum)))
	if result == 0 {
		return fmt.Errorf("GetProcessWorkingSetSize: %w", err)
	}
	if minimum >= required {
		memtrace.Printf("ensureWorkingSet: existing minimum is sufficient")
		return nil
	}
	if maximum < required {
		maximum = required
	}
	memtrace.Printf("ensureWorkingSet: call SetProcessWorkingSetSize (min=%d, max=%d)", required, maximum)
	result, _, err = setProcessWorkingSetSize.Call(uintptr(handle), required, maximum)
	if result == 0 {
		return fmt.Errorf("SetProcessWorkingSetSize: %w", err)
	}
	memtrace.Printf("ensureWorkingSet: working-set quota updated")
	return nil
}

func Mlock(logger *log.Logger) error {
	memtrace.Printf("Mlock: process-wide locking is unsupported on Windows")
	return errors.New("process-wide memory locking is not supported on Windows; lock individual values instead")
}

func Mlock2(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("Mlock2: protect string without erasing its source")
	return lockedMemory.protect(sensitive, false)
}

// BeginProtectedOperation prevents string reclamation until all operations end.
// The returned function is idempotent and reports idle-time cleanup failures.
func BeginProtectedOperation() func() error {
	return lockedMemory.mu.begin(lockedMemory.releasePending)
}

// Mlock2Move protects sensitive and erases the unlocked source bytes after
// relocation. The caller must exclusively own the source backing memory; it
// must not be shared, a substring of shared data, or a string literal.
func Mlock2Move(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("Mlock2Move: protect string and erase its source")
	return lockedMemory.protect(sensitive, true)
}

func (l *memoryLocker) protect(sensitive *string, eraseSource bool) error {
	if sensitive == nil {
		memtrace.Printf("protect: reject nil string pointer")
		return errors.New("cannot lock a nil string")
	}
	if len(*sensitive) == 0 {
		memtrace.Printf("protect: empty string needs no allocation")
		return nil
	}
	memtrace.Printf("protect: acquire allocation mutex and check existing backing")
	l.mu.Lock()
	defer l.mu.Unlock()

	address := uintptr(unsafe.Pointer(unsafe.StringData(*sensitive)))
	length := uintptr(len(*sensitive))
	for base, block := range l.allocations {
		if block.locked && address >= base && address-base < block.size &&
			length <= block.size-(address-base) {
			// Already backed by locked memory; there is no unlocked source.
			if block.pendingRelease && block.length > 0 {
				block.refs = 1
				block.pendingRelease = false
				l.allocations[base] = block
			}
			memtrace.Printf("protect: string already backed by locked memory")
			return nil
		}
	}
	// Reuse an existing locked value with identical content, so repeated
	// protection of unchanged values does not grow locked memory.
	memtrace.Printf("protect: check for an equal locked value")
	for base, block := range l.allocations {
		if !block.locked || block.length != length {
			continue
		}
		existing := unsafe.Slice((*byte)(unsafe.Pointer(base)), int(length))
		if subtle.ConstantTimeCompare(existing, unsafe.Slice(unsafe.StringData(*sensitive), int(length))) == 1 {
			memtrace.Printf("protect: point string at equal locked value and add an owner")
			source := *sensitive
			*sensitive = unsafe.String(&existing[0], int(length))
			if eraseSource {
				memtrace.Printf("protect: erase original string backing")
				clear(unsafe.Slice(unsafe.StringData(source), len(source)))
			}
			block.refs++
			block.pendingRelease = false
			l.allocations[base] = block
			return nil
		}
	}
	memtrace.Printf("protect: acquire a dedicated locked allocation")
	base, _, err := l.acquireLocked(length)
	if err != nil {
		return err
	}
	// base addresses VirtualAlloc memory outside the Go heap; the GC never
	// moves or frees it, so uintptr round trips are valid despite vet unsafeptr.
	buffer := unsafe.Slice((*byte)(unsafe.Pointer(base)), int(length))
	source := *sensitive
	memtrace.Printf("protect: copy string into locked memory and replace its backing")
	copy(buffer, source)
	*sensitive = unsafe.String(unsafe.SliceData(buffer), len(buffer))
	if eraseSource {
		memtrace.Printf("protect: erase original string backing")
		clear(unsafe.Slice(unsafe.StringData(source), len(source)))
	}
	record := l.allocations[base]
	record.length = length
	record.refs = 1
	l.allocations[base] = record
	memtrace.Printf("protect: record first owner of locked value")
	return nil
}

// Mlock2Release releases one protected owner of sensitive and blanks it. The
// allocation is erased, unlocked, and freed once its last owner releases it
// and no protected operation is active.
// Values the locker does not own, such as never-protected strings, are left
// untouched. Substring views of a protected value cannot be released.
func Mlock2Release(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("Mlock2Release: find and release string owner")
	return lockedMemory.releaseValue(sensitive)
}

func (l *memoryLocker) releaseValue(sensitive *string) error {
	if sensitive == nil || len(*sensitive) == 0 {
		memtrace.Printf("releaseValue: no string owner to release")
		return nil
	}
	address := uintptr(unsafe.Pointer(unsafe.StringData(*sensitive)))
	l.mu.Lock()
	defer l.mu.Unlock()
	block, owned := l.allocations[address]
	if !owned || !block.locked || block.length == 0 {
		// Not a protected value owned by this locker; nothing to release.
		memtrace.Printf("releaseValue: no owned allocation for this string")
		return nil
	}
	if uintptr(len(*sensitive)) != block.length {
		memtrace.Printf("releaseValue: reject partial view")
		return errors.New("cannot release a partial view of a protected value")
	}
	if block.refs > 0 {
		block.refs--
	}
	block.pendingRelease = block.refs == 0
	l.allocations[address] = block
	*sensitive = ""
	memtrace.Printf("releaseValue: blank string; %d owner(s) remaining", block.refs)
	if block.refs > 0 {
		return nil
	}
	if l.mu.active > 0 {
		memtrace.Printf("releaseValue: defer reclamation until all protected operations end")
		return nil
	}
	return l.releaseValueAllocation(address, block)
}

// releasePending is called with l.mu held, before admitting another operation.
func (l *memoryLocker) releasePending() error {
	var result error
	for address, block := range l.allocations {
		if block.pendingRelease {
			result = errors.Join(result, l.releaseValueAllocation(address, block))
		}
	}
	return result
}

// releaseValueAllocation requires l.mu to be held and no active operations.
func (l *memoryLocker) releaseValueAllocation(address uintptr, block allocation) error {
	memtrace.Printf("releaseValue: erase allocation, then call VirtualUnlock")
	if block.locked {
		clear(unsafe.Slice((*byte)(unsafe.Pointer(address)), int(block.size)))
		// Do not deduplicate against erased memory if unlocking fails.
		block.length = 0
		l.allocations[address] = block
		if err := l.unlock(address, block.size); err != nil {
			return fmt.Errorf("VirtualUnlock: %w", err)
		}
		block.locked = false
		l.allocations[address] = block
	}
	memtrace.Printf("releaseValue: VirtualUnlock succeeded; call VirtualFree")
	if err := l.free(address); err != nil {
		return fmt.Errorf("VirtualFree: %w", err)
	}
	delete(l.allocations, address)
	l.allocated -= block.size
	memtrace.Printf("releaseValue: VirtualFree succeeded; remove allocation from tracking")
	return nil
}

// acquireLocked allocates and locks a dedicated region holding length bytes
// and records it. The caller must hold l.mu.
func (l *memoryLocker) acquireLocked(length uintptr) (uintptr, uintptr, error) {
	memtrace.Printf("acquireLocked: round allocation up to whole pages and check size limits")
	if length > ^uintptr(0)-(l.pageSize-1) {
		return 0, 0, errors.New("locked memory allocation size overflows")
	}
	size := (length + l.pageSize - 1) / l.pageSize * l.pageSize
	if size > uintptr(^uint(0)>>1) {
		return 0, 0, errors.New("locked memory allocation is too large")
	}
	if size > ^uintptr(0)-l.allocated {
		return 0, 0, errors.New("total locked memory size overflows")
	}
	memtrace.Printf("acquireLocked: ensure working-set quota for %d bytes", l.allocated+size)
	if err := l.ensureQuota(l.allocated + size); err != nil {
		return 0, 0, err
	}
	memtrace.Printf("acquireLocked: call VirtualAlloc for %d bytes", size)
	base, err := l.alloc(size)
	if err != nil {
		return 0, 0, fmt.Errorf("VirtualAlloc (%d bytes): %w", size, err)
	}
	memtrace.Printf("acquireLocked: VirtualAlloc succeeded; call VirtualLock")
	if err := l.lock(base, size); err != nil {
		lockErr := fmt.Errorf("VirtualLock (%d bytes): %w", size, err)
		memtrace.Printf("acquireLocked: %v; call VirtualFree to roll back", lockErr)
		if freeErr := l.free(base); freeErr != nil {
			memtrace.Printf("acquireLocked: retain allocation after failed rollback")
			l.allocations[base] = allocation{size: size}
			l.allocated += size
			return 0, 0, errors.Join(lockErr, fmt.Errorf("VirtualFree: %w", freeErr))
		}
		return 0, 0, lockErr
	}
	l.allocations[base] = allocation{size: size, locked: true}
	l.allocated += size
	memtrace.Printf("acquireLocked: VirtualLock succeeded; track allocation")
	return base, size, nil
}

// LockedAlloc returns a zeroed buffer backed by dedicated locked memory, so
// sensitive data can be received directly into protected storage. Release it
// with LockedFree, or process-wide with MunlockAll.
func LockedAlloc(size int) ([]byte, error) {
	memtrace.Printf("mlock.LockedAlloc: allocate a locked buffer")
	return lockedMemory.allocate(size)
}

func (l *memoryLocker) allocate(size int) ([]byte, error) {
	if size <= 0 {
		return nil, errors.New("locked allocation size must be positive")
	}
	memtrace.Printf("allocate: acquire allocation mutex")
	l.mu.Lock()
	defer l.mu.Unlock()
	base, _, err := l.acquireLocked(uintptr(size))
	if err != nil {
		return nil, err
	}
	memtrace.Printf("allocate: return zeroed locked buffer")
	return unsafe.Slice((*byte)(unsafe.Pointer(base)), size), nil
}

// LockedFree erases and releases the locked allocation backing buf.
func LockedFree(buf []byte) error {
	memtrace.Printf("mlock.LockedFree: find and free buffer")
	return lockedMemory.releaseBuffer(buf)
}

func (l *memoryLocker) releaseBuffer(buf []byte) error {
	if len(buf) == 0 {
		memtrace.Printf("releaseBuffer: empty buffer needs no release")
		return nil
	}
	address := uintptr(unsafe.Pointer(unsafe.SliceData(buf)))
	l.mu.Lock()
	defer l.mu.Unlock()
	for base, block := range l.allocations {
		if address >= base && address-base < block.size {
			memtrace.Printf("releaseBuffer: erase allocation")
			clear(unsafe.Slice((*byte)(unsafe.Pointer(base)), int(block.size)))
			if block.locked {
				memtrace.Printf("releaseBuffer: call VirtualUnlock")
				if err := l.unlock(base, block.size); err != nil {
					// Erased but still locked; retained for a later retry.
					return fmt.Errorf("VirtualUnlock: %w", err)
				}
				block.locked = false
				l.allocations[base] = block
				memtrace.Printf("releaseBuffer: VirtualUnlock succeeded")
			}
			memtrace.Printf("releaseBuffer: call VirtualFree")
			if err := l.free(base); err != nil {
				return fmt.Errorf("VirtualFree: %w", err)
			}
			delete(l.allocations, base)
			l.allocated -= block.size
			memtrace.Printf("releaseBuffer: VirtualFree succeeded; remove allocation from tracking")
			return nil
		}
	}
	return errors.New("buffer is not backed by locked memory")
}

func MunlockAll(logger *log.Logger) error {
	memtrace.Printf("MunlockAll: release all tracked allocations")
	return lockedMemory.release()
}

func (l *memoryLocker) release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.mu.active > 0 {
		return errors.New("cannot release all locked memory while protected operations are active")
	}
	var result error
	memtrace.Printf("release: process %d tracked allocation(s)", len(l.allocations))
	for base, block := range l.allocations {
		if block.locked {
			memtrace.Printf("release: erase allocation, then call VirtualUnlock")
			clear(unsafe.Slice((*byte)(unsafe.Pointer(base)), int(block.size)))
			if err := l.unlock(base, block.size); err != nil {
				memtrace.Printf("release: VirtualUnlock failed; keep erased allocation for retry")
				result = errors.Join(result, fmt.Errorf("VirtualUnlock: %w", err))
				continue
			}
			block.locked = false
			l.allocations[base] = block
			memtrace.Printf("release: VirtualUnlock succeeded")
		}
		memtrace.Printf("release: call VirtualFree")
		if err := l.free(base); err != nil {
			memtrace.Printf("release: VirtualFree failed; keep allocation for retry")
			result = errors.Join(result, fmt.Errorf("VirtualFree: %w", err))
			continue
		}
		delete(l.allocations, base)
		l.allocated -= block.size
		memtrace.Printf("release: VirtualFree succeeded; remove allocation from tracking")
	}
	return result
}
