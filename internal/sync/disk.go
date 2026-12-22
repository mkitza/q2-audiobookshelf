package sync

import (
	"log"
	"syscall"
)

// The card's free bytes at path (statvfs, the plan's §9.2) — the Engine.Free field's default,
// so a test fakes a nearly full card per engine instead of racing a global.
func statfsFree(path string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// logf keeps the engine's notes in the app's log; a var for the tests' quiet.
var logf = log.Printf
