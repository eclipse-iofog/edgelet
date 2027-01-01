package gps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	webHandlerModuleName = "GPS Web Handler"
	defaultIPAPIURL      = "https://ipv4-check-perf.radar.cloudflare.com/api/info"
	timeout              = 10 * time.Second
	maxLookupBodyBytes   = 64 * 1024
)

var ipAPIURL = defaultIPAPIURL

// WebHandler finds the position of the node from its public IP address.
type WebHandler struct {
	client *http.Client
}

// NewWebHandler creates a new WebHandler
func NewWebHandler() *WebHandler {
	return &WebHandler{
		client: &http.Client{
			Timeout: timeout,
		},
	}
}

// Lookup asks the IP location service once and returns the position as "lat,lon".
func (w *WebHandler) Lookup(parent context.Context) (string, error) {
	logging.LogDebug(webHandlerModuleName, "Looking up coordinates from IP-based location service")

	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	body, err := readLookupJSON(ctx, w.client, ipAPIURL)
	if err != nil {
		return "", err
	}

	var locationData struct {
		Latitude  *flexFloat `json:"latitude"`
		Longitude *flexFloat `json:"longitude"`
	}
	if err := json.Unmarshal(body, &locationData); err != nil {
		return "", fmt.Errorf("failed to parse location response: %w", err)
	}
	if locationData.Latitude == nil || locationData.Longitude == nil {
		return "", errors.New("location provider missing latitude/longitude fields")
	}
	lat := float64(*locationData.Latitude)
	lon := float64(*locationData.Longitude)
	if !validCoordinates(lat, lon) {
		return "", fmt.Errorf("location provider returned coordinates out of range: %f,%f", lat, lon)
	}

	return formatCoordinates(lat, lon), nil
}

// formatCoordinates gives the stored form of a position: five decimals, about one meter.
func formatCoordinates(lat, lon float64) string {
	return fmt.Sprintf("%.5f,%.5f", lat, lon)
}

func validCoordinates(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return false
	}
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

// flexFloat accepts a JSON number or a numeric string.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || string(data) == "null" {
		return errors.New("empty coordinate")
	}
	if data[0] == '"' {
		var raw string
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil {
			return err
		}
		*f = flexFloat(value)
		return nil
	}
	var value float64
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*f = flexFloat(value)
	return nil
}

func readLookupJSON(ctx context.Context, client *http.Client, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create location request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to get location: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected location status code: %d", resp.StatusCode)
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); ct != "" && !strings.Contains(ct, "json") {
		return nil, fmt.Errorf("location provider returned non-JSON content type %q", resp.Header.Get("Content-Type"))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLookupBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read location response: %w", err)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] == '<' {
		return nil, errors.New("location provider returned an unexpected response")
	}
	return trimmed, nil
}
