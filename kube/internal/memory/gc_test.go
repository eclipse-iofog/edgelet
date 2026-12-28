package memory

import (
	"runtime/debug"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestChildEnv(t *testing.T) {
	env := []string{"PATH=/bin"}
	for _, tc := range []struct {
		name, gogc string
		want       []string
	}{
		{"default", "", []string{"PATH=/bin", "GOGC=50"}},
		{"operator", "80", []string{"PATH=/bin"}},
		{"operator off", "off", []string{"PATH=/bin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOGC", tc.gogc)
			if got := ChildEnv(slices.Clone(env)); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLowerAfterStart(t *testing.T) {
	for _, tc := range []struct {
		name, gogc string
		stop       bool
		want       int
	}{
		{"default", "", false, gcPercent},
		{"operator", "80", false, 100},
		{"stopped during the start", "", true, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOGC", tc.gogc)
			old := debug.SetGCPercent(100)
			t.Cleanup(func() { debug.SetGCPercent(old) })
			synctest.Test(t, func(t *testing.T) {
				stop := LowerAfterStart()
				defer stop()
				time.Sleep(startTime - time.Second)
				if got := currentPercent(); got != 100 {
					t.Fatalf("during the start: %d", got)
				}
				if tc.stop {
					stop()
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if got := currentPercent(); got != tc.want {
					t.Fatalf("after the start: %d, want %d", got, tc.want)
				}
			})
		})
	}
}

// currentPercent reads the value. The runtime only gives it when it is set.
func currentPercent() int {
	percent := debug.SetGCPercent(100)
	debug.SetGCPercent(percent)
	return percent
}
