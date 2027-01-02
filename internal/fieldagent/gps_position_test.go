package fieldagent

import (
	"net/http"
	"testing"
	"time"
)

// newGPSSyncAgent returns a provisioned agent after its first poll, with this GPS mode
// and position, and a Controller that has no position yet.
func newGPSSyncAgent(t *testing.T, mode, coordinates string) (*FieldAgent, *configController) {
	t.Helper()
	fa, ctl := newConfigSyncAgent(t, 10, false)
	cfg := fa.config
	prevMode, prevCoordinates := cfg.GPSMode, cfg.GPSCoordinates
	t.Cleanup(func() { cfg.GPSMode, cfg.GPSCoordinates = prevMode, prevCoordinates })
	cfg.GPSMode, cfg.GPSCoordinates = mode, coordinates
	cfg.StoreGPSPosition(mode, coordinates)
	t.Cleanup(func() { cfg.StoreGPSPosition(cfg.GPSMode, "") })
	fa.state.SetInitialization(false)
	return fa, ctl
}

func (c *configController) setConfig(values map[string]any, pending bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range values {
		c.config[k] = v
	}
	c.pending = pending
}

func (c *configController) requirePosition(t *testing.T, latitude, longitude any, posts int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.config["latitude"] != latitude || c.config["longitude"] != longitude {
		t.Errorf("position on the controller = %v,%v, want %v,%v", c.config["latitude"], c.config["longitude"], latitude, longitude)
	}
	if c.gpsPosts != posts {
		t.Errorf("GPS posts = %d, want %d", c.gpsPosts, posts)
	}
}

func TestPollRepeatsFailedGPSPost(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "dynamic", "41.01510,28.97950")
	ctl.gpsStatus = http.StatusBadRequest
	if err := fa.InstanceGPSConfigUpdated(); err == nil {
		t.Error("a refused post returned no error")
	}
	ctl.requirePosition(t, nil, nil, 1)

	ctl.gpsStatus = 0
	pollChanges(t, fa)
	ctl.requirePosition(t, 41.0151, 28.9795, 2)
	pollChanges(t, fa)
	ctl.requirePosition(t, 41.0151, 28.9795, 2)
}

func TestPollSendsPositionFoundWhileDisconnected(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "auto", "41.01510,28.97950")
	fa.state.SetControllerVerified(false)
	if err := fa.InstanceGPSConfigUpdated(); err != nil {
		t.Fatal(err)
	}
	ctl.requirePosition(t, nil, nil, 0)
	fa.state.SetControllerVerified(true)
	pollChanges(t, fa)
	ctl.requirePosition(t, 41.0151, 28.9795, 1)
}

func TestGPSPostWaitsForMovement(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "dynamic", "41.01510,28.97950")
	sync := func(coordinates string) {
		t.Helper()
		fa.config.StoreGPSPosition(fa.config.GPSMode, coordinates)
		if err := fa.InstanceGPSConfigUpdated(); err != nil {
			t.Fatal(err)
		}
	}
	sync("41.01510,28.97950")
	sync("41.01515,28.97950") // 5.6 m
	ctl.requirePosition(t, 41.0151, 28.9795, 1)
	sync("41.01520,28.97950") // 11.1 m
	ctl.requirePosition(t, 41.0152, 28.9795, 2)

	sync("41.01521,28.97950")
	ctl.requirePosition(t, 41.0152, 28.9795, 2)
	fa.gpsPosts.at = time.Now().Add(-gpsPostInterval)
	sync("41.01521,28.97950")
	ctl.requirePosition(t, 41.01521, 28.9795, 3)

	// A position set by hand is exact.
	fa.config.GPSMode = "manual"
	sync("41.01522,28.97950")
	ctl.requirePosition(t, 41.01522, 28.9795, 4)

	// Another agent on the Controller has no position yet.
	fa.config.SetIOFogUUID("agent-2")
	sync("41.01522,28.97950")
	ctl.requirePosition(t, 41.01522, 28.9795, 5)
}

func TestDefaultCoordinatesAreNotAPosition(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "dynamic", "0,0")
	ctl.setConfig(map[string]any{"latitude": 41.0151, "longitude": 28.9795}, false)
	for _, coordinates := range []string{"0,0", "0.00000,0.00000", ""} {
		fa.config.StoreGPSPosition(fa.config.GPSMode, coordinates)
		pollChanges(t, fa)
		if err := fa.postFogConfig(); err != nil {
			t.Fatal(err)
		}
		ctl.requirePosition(t, 41.0151, 28.9795, 0)
	}
	fa.config.GPSMode, fa.config.GPSCoordinates = "manual", "0,0"
	pollChanges(t, fa)
	ctl.requirePosition(t, 0.0, 0.0, 1)
}

func TestConfigPostCarriesThePosition(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "auto", "41.01510,28.97950")
	if err := fa.postFogConfig(); err != nil {
		t.Fatal(err)
	}
	pollChanges(t, fa)
	ctl.requirePosition(t, 41.0151, 28.9795, 0)
}

func TestPositionSetOnControllerReachesTheNode(t *testing.T) {
	const local = "41.01510,28.97950"
	for name, tc := range map[string]struct {
		localMode string
		config    map[string]any
		want      string
	}{
		"manual":               {"auto", map[string]any{"gpsMode": "manual", "latitude": 35.68123, "longitude": 139.76712}, "35.68123,139.76712"},
		"new manual position":  {"manual", map[string]any{"latitude": 35.68123, "longitude": 139.76712}, "35.68123,139.76712"},
		"on the equator":       {"manual", map[string]any{"latitude": 0.0, "longitude": 139.76712}, "0.00000,139.76712"},
		"off":                  {"auto", map[string]any{"gpsMode": "off", "latitude": 35.68123, "longitude": 139.76712}, "35.68123,139.76712"},
		"auto":                 {"auto", map[string]any{"gpsMode": "auto", "latitude": 35.68123, "longitude": 139.76712}, local},
		"manual to dynamic":    {"manual", map[string]any{"gpsMode": "dynamic", "latitude": 35.68123, "longitude": 139.76712}, local},
		"manual, not set":      {"auto", map[string]any{"gpsMode": "manual", "latitude": nil, "longitude": nil}, local},
		"manual, only default": {"auto", map[string]any{"gpsMode": "manual", "latitude": 0.0, "longitude": 0.0}, local},
	} {
		t.Run(name, func(t *testing.T) {
			fa, ctl := newGPSSyncAgent(t, tc.localMode, local)
			ctl.setConfig(tc.config, true)

			// A new position of the node does not replace the one that was set.
			if err := fa.InstanceGPSConfigUpdated(); err != nil {
				t.Fatal(err)
			}
			ctl.requirePosition(t, tc.config["latitude"], tc.config["longitude"], 0)

			pollChanges(t, fa)
			if got := fa.config.GetGPSCoordinates(); got != tc.want {
				t.Errorf("coordinates = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNodeRepairsItsPositionOnController(t *testing.T) {
	for _, wrong := range []map[string]any{
		{"latitude": 35.68123, "longitude": 139.76712}, {"latitude": nil, "longitude": nil},
	} {
		fa, ctl := newGPSSyncAgent(t, "auto", "41.01510,28.97950")
		pollChanges(t, fa)
		ctl.setConfig(wrong, true)
		ctl.setConfig(map[string]any{"gpsMode": "auto"}, true)
		pollChanges(t, fa)
		pollChanges(t, fa)
		ctl.requirePosition(t, 41.0151, 28.9795, 2)
	}
}

func TestManualModeWithoutNewCoordinatesKeepsNewerPosition(t *testing.T) {
	for _, mode := range []string{"manual", "off"} {
		fa, ctl := newGPSSyncAgent(t, "dynamic", "41.01510,28.97950")
		pollChanges(t, fa)
		fa.config.StoreGPSPosition("dynamic", "42.00000,29.00000") // found while offline
		ctl.setConfig(map[string]any{"gpsMode": mode}, true)
		pollChanges(t, fa)
		if got := fa.config.GetGPSCoordinates(); got != "42.00000,29.00000" {
			t.Errorf("%s: coordinates = %s", mode, got)
		}
		pollChanges(t, fa)
		ctl.requirePosition(t, 42.0, 29.0, 2)
	}
}

func TestShortCoordinatesFromControllerKeepManualPosition(t *testing.T) {
	const local = "35.68123,139.76712"
	for _, posted := range []bool{true, false} {
		fa, ctl := newGPSSyncAgent(t, "manual", local)
		if posted {
			pollChanges(t, fa)
		}
		ctl.setConfig(map[string]any{"latitude": 35.6812, "longitude": 139.767}, true)
		pollChanges(t, fa)
		if got := fa.config.GetGPSCoordinates(); got != local {
			t.Errorf("coordinates = %s, want %s", got, local)
		}
		ctl.setConfig(map[string]any{"latitude": 35.68123, "longitude": 139.767}, true)
		pollChanges(t, fa)
		if got := fa.config.GetGPSCoordinates(); got != "35.68123,139.76700" {
			t.Errorf("small change: coordinates = %s", got)
		}
	}
}

func TestZeroOnControllerIsNotAPosition(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "manual", "41.01510,28.97950")
	pollChanges(t, fa)
	ctl.setConfig(map[string]any{"latitude": 0.0, "longitude": 0.0}, true)
	pollChanges(t, fa)
	pollChanges(t, fa)
	ctl.requirePosition(t, 41.0151, 28.9795, 2)
}

func TestCoordinatesInTheFileAreNotAFoundPosition(t *testing.T) {
	fa, ctl := newGPSSyncAgent(t, "auto", "")
	fa.config.GPSCoordinates = "3.00000,4.00000"
	pollChanges(t, fa)
	if err := fa.postFogConfig(); err != nil {
		t.Fatal(err)
	}
	ctl.requirePosition(t, nil, nil, 0)
}
