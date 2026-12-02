//go:build !windows || !memlocktrace

package memtrace

func Printf(string, ...any) {}
