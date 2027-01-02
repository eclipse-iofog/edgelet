package fieldagent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	// gpsPostDistance is the movement in meters that is sent at once. A receiver that does
	// not move reports positions that differ by a few meters.
	gpsPostDistance = 10.0
	// gpsPostInterval is the longest time that a smaller movement waits.
	gpsPostInterval = time.Hour

	earthRadius = 6371000.0 // meters
)

// gpsPosts remembers the position that the Controller has, from a post that it accepted
// or from its config.
type gpsPosts struct {
	mu       sync.Mutex // held during a post, so posts do not overtake each other
	known    bool
	uuid     string
	position gpsPosition
	at       time.Time
}

type gpsPosition struct {
	latitude, longitude float64
}

// currentGPSPosition returns the position of the node and whether it was set by hand.
// In auto and dynamic mode only a position that Edgelet found counts, not the coordinates
// in the configuration. Coordinates 0,0 are the default and count only in manual mode.
func currentGPSPosition(cfg *config.Config) (position gpsPosition, fixed, ok bool) {
	mode, _, _ := cfg.GPSSettings()
	fixed = isFixedGPSMode(mode)
	coordinates := cfg.FoundGPSPosition()
	if fixed {
		coordinates = cfg.GetGPSCoordinates()
	}
	position.latitude, position.longitude, ok = parseGPSCoordinates(coordinates)
	if position == (gpsPosition{}) && !strings.EqualFold(mode, "manual") {
		ok = false
	}
	return position, fixed, ok
}

// isFixedGPSMode reports whether Edgelet does not look for the position in this mode.
func isFixedGPSMode(mode string) bool {
	return strings.EqualFold(mode, "manual") || strings.EqualFold(mode, "off")
}

// InstanceGPSConfigUpdated sends a new position to the Controller.
func (fa *FieldAgent) InstanceGPSConfigUpdated() error {
	if err := fa.syncGPSPosition(); err != nil {
		return fmt.Errorf("unable to post the GPS position, the next poll tries again: %w", err)
	}
	return nil
}

// syncGPSPosition posts the position when the Controller does not have it. It runs after
// each new position and after each poll, so a post that failed is repeated.
func (fa *FieldAgent) syncGPSPosition() error {
	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		return nil
	}
	client := fa.getAPIClient()
	if client == nil {
		return errors.New("api client is not initialized")
	}

	fa.gpsPosts.mu.Lock()
	defer fa.gpsPosts.mu.Unlock()
	cfg := config.GetInstance()
	position, fixed, ok := currentGPSPosition(cfg)
	uuid, _ := cfg.NodeIdentity()
	if !ok || !fa.gpsPosts.isNews(uuid, position, fixed, time.Now()) {
		return nil
	}

	parent := fa.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	// A position that was set on the Controller must not be replaced by the old one.
	pending, err := fa.controllerConfigChangePending(ctx, client)
	if err != nil {
		return fmt.Errorf("unable to check for a config change on the controller: %w", err)
	}
	if pending {
		logging.LogDebug(moduleName, "Skipping the GPS position: a config change from the controller is pending")
		return nil
	}
	if _, err := client.Request(ctx, "config/gps", PATCH, nil, map[string]any{
		"latitude":  position.latitude,
		"longitude": position.longitude,
	}); err != nil {
		return err
	}
	fa.gpsPosts.setLocked(uuid, position)
	logging.LogDebug(moduleName, "GPS position posted to the controller")
	return nil
}

// isNews reports whether the Controller needs this position now.
func (p *gpsPosts) isNews(uuid string, position gpsPosition, fixed bool, now time.Time) bool {
	if !p.known || p.uuid != uuid {
		return true
	}
	if p.position == position {
		return false
	}
	return fixed || now.Sub(p.at) >= gpsPostInterval || p.position.distance(position) >= gpsPostDistance
}

func (p *gpsPosts) setLocked(uuid string, position gpsPosition) {
	p.known, p.uuid, p.position, p.at = true, uuid, position, time.Now()
}

// distance returns the distance to other in meters (haversine formula).
func (p gpsPosition) distance(other gpsPosition) float64 {
	rad := func(degrees float64) float64 { return degrees * math.Pi / 180 }
	lat := math.Sin(rad(other.latitude-p.latitude) / 2)
	lon := math.Sin(rad(other.longitude-p.longitude) / 2)
	h := lat*lat + math.Cos(rad(p.latitude))*math.Cos(rad(other.latitude))*lon*lon
	return 2 * earthRadius * math.Asin(math.Min(1, math.Sqrt(h)))
}

// takeControllerPosition records the position in a Controller config. It returns the
// coordinates for the gpsCoordinates setting when somebody set a new position there. In
// auto and dynamic mode the position is the one that the node finds, so nothing is set;
// the next syncGPSPosition corrects a wrong one on the Controller.
func (fa *FieldAgent) takeControllerPosition(configs map[string]any) (string, bool) {
	cfg := config.GetInstance()
	mode, _, _ := cfg.GPSSettings()
	if value, ok := configs["gpsMode"].(string); ok && value != "" {
		mode = value
	}
	uuid, _ := cfg.NodeIdentity()

	p := &fa.gpsPosts
	p.mu.Lock()
	defer p.mu.Unlock()
	latitude, latOK := configs["latitude"].(float64)
	longitude, lonOK := configs["longitude"].(float64)
	if !latOK || !lonOK {
		p.known = false
		return "", false
	}
	received := gpsPosition{latitude, longitude}
	if p.known && p.uuid == uuid && received.isCopyOf(p.position) {
		return "", false // not changed there, and the node can have a newer one
	}
	local, _, ok := currentGPSPosition(cfg)
	if ok && received.isCopyOf(local) {
		p.setLocked(uuid, local)
		return "", false
	}
	p.setLocked(uuid, received.rounded())
	if !isFixedGPSMode(mode) || received == (gpsPosition{}) {
		return "", false
	}
	return fmt.Sprintf("%.5f,%.5f", latitude, longitude), true
}

// rounded returns the position with the five decimals of the gpsCoordinates setting.
func (p gpsPosition) rounded() gpsPosition {
	round := func(value float64) float64 {
		result, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 5, 64), 64)
		return result
	}
	return gpsPosition{round(p.latitude), round(p.longitude)}
}

// isCopyOf reports whether p is original as a Controller returns it. Before v3.9.7, a
// Controller with MySQL or MariaDB returns only six significant digits.
func (p gpsPosition) isCopyOf(original gpsPosition) bool {
	short := func(value float64) float64 {
		result, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'g', 6, 64), 64)
		return result
	}
	return p.rounded() == original.rounded() ||
		p == gpsPosition{short(original.latitude), short(original.longitude)}
}

func parseGPSCoordinates(raw string) (float64, float64, bool) {
	parts := strings.Split(raw, ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	lat, latErr := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lon, lonErr := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if latErr != nil || lonErr != nil {
		return 0, 0, false
	}
	return lat, lon, true
}
