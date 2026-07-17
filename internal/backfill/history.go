package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

func isNotFound(err error) bool { return errors.Is(err, errNotFound) }

// vmMinTime is the earliest timestamp VictoriaMetrics accepts (Unix epoch).
var vmMinTime = time.Unix(0, 0).UTC()

const historyUserAgent = "spaceweather-exporter/0.1 (+https://github.com/jespino/vm-space-weather)"

// fetchBody GETs url and returns the response body, retrying transient
// failures. A 404 is returned as errNotFound so callers can skip missing
// files (archives have gaps) without burning retries.
var errNotFound = fmt.Errorf("not found")

func fetchBody(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", historyUserAgent)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return nil, fmt.Errorf("GET %s: %w", url, errNotFound)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("GET %s: unexpected status %s", url, resp.Status)
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("GET %s: reading body: %w", url, err)
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

func fetchJSON(ctx context.Context, client *http.Client, url string, v any) error {
	body, err := fetchBody(ctx, client, url)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("GET %s: decoding JSON: %w", url, err)
	}
	return nil
}

var hrefRe = regexp.MustCompile(`href="([^"?/][^"?]*)"`)

// listLinks scrapes the relative hrefs from an Apache-style directory index.
// Archive filenames embed processing-version strings that change on
// reprocessing, so files must be discovered from listings, never constructed.
func listLinks(ctx context.Context, client *http.Client, url string) ([]string, error) {
	body, err := fetchBody(ctx, client, url)
	if err != nil {
		return nil, err
	}
	var links []string
	for _, m := range hrefRe.FindAllStringSubmatch(string(body), -1) {
		links = append(links, m[1])
	}
	return links, nil
}

// monthStart returns the first instant of t's month.
func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// dayStart returns the first instant of t's day.
func dayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// clampRange narrows [from, to] to the window a source actually covers and
// reports whether anything is left to fetch.
func clampRange(from, to, earliest, latest time.Time) (time.Time, time.Time, bool) {
	if from.Before(earliest) {
		from = earliest
	}
	if to.After(latest) {
		to = latest
	}
	return from, to, !from.After(to)
}
