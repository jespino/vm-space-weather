package backfill

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"
)

// GFZ Potsdam is the official producer of the planetary Kp index and serves
// the complete series (1932 onwards, 3-hourly) as JSON, licensed CC BY 4.0.
// The values are imported into the same metric the live SWPC feed uses so
// dashboards get one continuous series; note the trailing ~2 weeks are
// preliminary ("pre") and are revised by GFZ, so re-running the backfill
// periodically refreshes them.
const gfzBase = "https://kp.gfz.de/app/json/"

type gfzResponse struct {
	Kp       []float64 `json:"Kp"`
	Datetime []string  `json:"datetime"`
	Status   []string  `json:"status"`
}

func backfillKpHistory(ctx context.Context, client *http.Client, imp *vmImporter, from, to time.Time) error {
	// GFZ can serve the whole series in one ~10 MB response, but decade
	// chunks give retry granularity and progress logging for free.
	from, to, ok := clampRange(from, to, vmMinTime, time.Now().UTC())
	if !ok {
		return nil
	}
	for chunk := from; chunk.Before(to); {
		chunkEnd := chunk.AddDate(10, 0, 0)
		if chunkEnd.After(to) {
			chunkEnd = to
		}
		u := gfzBase + "?" + url.Values{
			"start": {chunk.Format("2006-01-02T15:04:05Z")},
			"end":   {chunkEnd.Format("2006-01-02T15:04:05Z")},
			"index": {"Kp"},
		}.Encode()
		var resp gfzResponse
		if err := fetchJSON(ctx, client, u, &resp); err != nil {
			return err
		}
		if len(resp.Kp) != len(resp.Datetime) {
			return fmt.Errorf("GFZ response arrays disagree: %d values, %d timestamps", len(resp.Kp), len(resp.Datetime))
		}
		for i, ts := range resp.Datetime {
			t, err := time.Parse(time.RFC3339, ts)
			if err != nil {
				continue
			}
			if err := imp.add("spaceweather_planetary_k_index_estimated", nil, resp.Kp[i], t); err != nil {
				return err
			}
		}
		log.Printf("backfill kp_history: %s to %s: %d values", chunk.Format("2006-01-02"), chunkEnd.Format("2006-01-02"), len(resp.Kp))
		chunk = chunkEnd
	}
	return nil
}
