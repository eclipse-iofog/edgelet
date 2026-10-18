package fieldagent

import (
	"fmt"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/natswatch"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/volumemount"
)

const natsWatchInterval = time.Minute

var (
	natsWatcherOnce sync.Once
	natsWatcher     *natswatch.Watcher
)

// sharedNatsWatcher is the node's NATS watcher: the worker ticks
// it, the status reports what it last found.
func sharedNatsWatcher() *natswatch.Watcher {
	natsWatcherOnce.Do(func() {
		natsWatcher = natswatch.New(natswatch.Actions{
			Locate:  locateNatsMicroservice,
			Probe:   natswatch.Probe,
			Resync:  func() { volumemount.GetInstance().ResyncAll() },
			Restart: func(uuid string) error { return processmanager.GetInstance().RestartMicroservice(uuid) },
		})
	})
	return natsWatcher
}

// locateNatsMicroservice returns the uuid of the node's NATS system microservice:
// the one the Controller marks isNats (it does not send isSystem).
func locateNatsMicroservice() string {
	for _, ms := range processmanager.GetInstance().GetLatestMicroservices() {
		if ms != nil && ms.IsNats {
			return ms.MicroserviceUUID
		}
	}
	return ""
}

// natsWatchWorker checks the node's NATS once a minute.
func (fa *FieldAgent) natsWatchWorker() {
	defer fa.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			logging.LogError(moduleName, "Panic recovered in NATS watch worker", fmt.Errorf("%v", r))
		}
	}()
	if !fa.waitForDaemonOperational(fa.ctx) {
		return
	}
	ticker := time.NewTicker(natsWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-fa.ctx.Done():
			return
		case <-ticker.C:
			sharedNatsWatcher().Tick()
		}
	}
}
