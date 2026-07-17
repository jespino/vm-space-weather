// Package swpc provides a small client for NOAA SWPC's JSON data products:
// fetching, timestamp parsing, and the record shapes of the feeds this
// exporter consumes.
package swpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Base is the root URL of NOAA SWPC's data services.
const Base = "https://services.swpc.noaa.gov"

const userAgent = "spaceweather-exporter/0.1 (+https://github.com/jespino/vm-space-weather)"

// FetchJSON GETs url and decodes the JSON response body into v.
func FetchJSON(ctx context.Context, client *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: unexpected status %s", url, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("GET %s: decoding JSON: %w", url, err)
	}
	return nil
}

// timeFormats covers the timestamp variants used across SWPC products.
var timeFormats = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05.000",
	"2006-01-02 15:04:05",
	"2006-01-02",
	"2006-01",
}

// ParseTime parses a timestamp in any of the formats used by SWPC products.
func ParseTime(s string) (time.Time, error) {
	for _, layout := range timeFormats {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time format %q", s)
}
