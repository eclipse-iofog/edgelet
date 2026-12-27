// Package memory keeps the memory of the long-running processes low.
package memory

import (
	"os"
	"runtime/debug"
	"strconv"
	"time"
)

// gcPercent is how much the heap may grow before the next collection. Go
// uses 100. The processes are idle most of the time, so the extra collections
// cost little CPU.
const gcPercent = 50

// startTime is how long the server keeps the default of Go after it is ready. A
// start allocates much in a short time, and more collections would make it
// slower.
const startTime = 30 * time.Second

// ChildEnv returns env with the lower value for a child process. The
// containerd shims inherit it too, but they set a lower value of their own.
// A GOGC that the operator set stays.
func ChildEnv(env []string) []string {
	if operatorSet() {
		return env
	}
	return append(env, "GOGC="+strconv.Itoa(gcPercent))
}

// LowerAfterStart sets the lower value in this process once the start is over.
// The returned function cancels that. A GOGC that the operator set stays.
func LowerAfterStart() func() bool {
	if operatorSet() {
		return func() bool { return false }
	}
	return time.AfterFunc(startTime, func() { debug.SetGCPercent(gcPercent) }).Stop
}

func operatorSet() bool {
	return os.Getenv("GOGC") != ""
}
