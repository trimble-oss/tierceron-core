//go:build memlocktrace

package memtrace

import "fmt"

func Printf(format string, args ...any) {
	fmt.Printf("[memlock] "+format+"\n", args...)
}
