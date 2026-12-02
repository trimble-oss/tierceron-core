//go:build windows

package memprotectopts

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"github.com/trimble-oss/tierceron-core/v2/internal/memtrace"
	"github.com/trimble-oss/tierceron-core/v2/util/mlock"
	"golang.org/x/sys/windows"
)

const (
	MEM_COMMIT     = windows.MEM_COMMIT
	MEM_RESERVE    = windows.MEM_RESERVE
	PAGE_READWRITE = windows.PAGE_READWRITE
)

// MemProtectInit verifies the Windows API provider. Each value is locked separately.
func MemProtectInit(logger *log.Logger) error {
	memtrace.Printf("MemProtectInit: acquire provider verification mutex")
	kernelTrust.Lock()
	defer kernelTrust.Unlock()
	if kernelTrust.verified {
		memtrace.Printf("MemProtectInit: provider already verified")
		return nil
	}
	if err := verifyKernelTrust(); err != nil {
		memtrace.Printf("MemProtectInit: provider verification failed: %v", err)
		return err
	}
	kernelTrust.verified = true
	memtrace.Printf("MemProtectInit: provider verified")
	return nil
}

// MemUnprotectAll releases pages locked by MemProtect. It fails without
// releasing memory while any protected operation is active.
func MemUnprotectAll(logger *log.Logger) error {
	memtrace.Printf("MemUnprotectAll: release all protected allocations")
	return mlock.MunlockAll(logger)
}

func SetChattr(f *os.File) error {
	return nil
}

func UnsetChattr(f *os.File) error {
	return nil
}

var kernelTrust struct {
	sync.Mutex
	verified bool
}

func verifyKernelTrust() error {
	memtrace.Printf("verifyKernelTrust: prepare kernel32.dll path and trust data")
	dllPath := filepath.Join("C:\\Windows\\System32", "kernel32.dll")
	evsignedfile16, err := windows.UTF16PtrFromString(dllPath)
	if err != nil {
		return err
	}
	data := &windows.WinTrustData{
		Size:             uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:         windows.WTD_UI_NONE,
		RevocationChecks: windows.WTD_REVOKE_WHOLECHAIN,
		UnionChoice:      windows.WTD_CHOICE_FILE,
		StateAction:      windows.WTD_STATEACTION_VERIFY,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&windows.WinTrustFileInfo{
			Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
			FilePath: evsignedfile16,
		}),
	}
	memtrace.Printf("verifyKernelTrust: call WinVerifyTrustEx (VERIFY)")
	verifyErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	memtrace.Printf("verifyKernelTrust: call WinVerifyTrustEx (CLOSE)")
	return errors.Join(verifyErr, windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data))
}

// MemProtect protects sensitive memory
func MemProtect(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("MemProtect: verify provider, then protect string")
	if err := MemProtectInit(logger); err != nil {
		return err
	}
	return mlock.Mlock2(logger, sensitive)
}

// MemProtectMove protects sensitive memory and erases the unlocked source copy
// left behind by relocation into dedicated locked memory. The caller must
// exclusively own the value's backing memory; it must not be shared, a
// substring of shared data, or a string literal.
func MemProtectMove(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("MemProtectMove: verify provider, protect string, and erase source")
	if err := MemProtectInit(logger); err != nil {
		return err
	}
	return mlock.Mlock2Move(logger, sensitive)
}

// MemRelease releases one protected owner of sensitive and blanks it; the
// backing allocation is erased and freed when its last owner releases it and
// no protected operation is active.
// Values that were never protected are left untouched.
func MemRelease(logger *log.Logger, sensitive *string) error {
	memtrace.Printf("MemRelease: release protected string owner")
	return mlock.Mlock2Release(logger, sensitive)
}

// LockedAlloc returns a zeroed buffer backed by locked memory, so sensitive
// data can be received directly into protected storage. Release with LockedFree.
func LockedAlloc(size int) ([]byte, error) {
	memtrace.Printf("LockedAlloc: verify provider before allocating buffer")
	if err := MemProtectInit(nil); err != nil {
		return nil, err
	}
	return mlock.LockedAlloc(size)
}

// LockedFree erases and releases the locked allocation backing buf.
func LockedFree(buf []byte) error {
	memtrace.Printf("LockedFree: release protected buffer")
	return mlock.LockedFree(buf)
}
