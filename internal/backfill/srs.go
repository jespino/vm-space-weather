package backfill

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// NCEI mirrors SWPC's daily Solar Region Summary reports back to 1996 over
// HTTPS. Each report is issued at 00:30 UTC and describes the regions
// observed the PREVIOUS day, matching the observed_date semantics of the
// live solar_regions.json feed. The SRS files carry no flare probabilities
// or per-region event counts — those exist nowhere in machine-readable form
// beyond the live feed's ~30-day window.
const srsBase = "https://www.ngdc.noaa.gov/stp/space-weather/swpc-products/daily_reports/solar_region_summaries/"

var srsEarliest = time.Date(1996, 1, 1, 0, 0, 0, 0, time.UTC)

// srsFetchers is the number of concurrent SRS downloads: a full backfill is
// ~11k small files, so a few parallel fetches hide the request latency
// without hammering NCEI.
const srsFetchers = 4

func backfillSRS(ctx context.Context, client *http.Client, imp *vmImporter, from, to time.Time) error {
	from, to, ok := clampRange(from, to, srsEarliest, time.Now().UTC())
	if !ok {
		return nil
	}

	type fetched struct {
		day  time.Time
		body []byte
		err  error
	}
	days := make(chan time.Time)
	results := make(chan fetched)
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	for range srsFetchers {
		go func() {
			for day := range days {
				// The file dated D reports the regions observed on D-1.
				url := fmt.Sprintf("%s%04d/%02d/%sSRS.txt", srsBase, day.Year(), int(day.Month()), day.Format("20060102"))
				body, err := fetchBody(fetchCtx, client, url)
				select {
				case results <- fetched{day, body, err}:
				case <-fetchCtx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(days)
		// Reports for observed days from..to are issued the following day.
		for day := dayStart(from).AddDate(0, 0, 1); !day.After(dayStart(to).AddDate(0, 0, 1)); day = day.AddDate(0, 0, 1) {
			select {
			case days <- day:
			case <-fetchCtx.Done():
				return
			}
		}
	}()

	total := dayStart(to).Sub(dayStart(from))/(24*time.Hour) + 1
	missing, imported := 0, 0
	for range total {
		r := <-results
		if r.err != nil {
			if isNotFound(r.err) {
				missing++ // the archive has occasional gap days
				continue
			}
			return r.err
		}
		if err := importSRSDay(imp, string(r.body), r.day.AddDate(0, 0, -1)); err != nil {
			return err
		}
		imported++
		if imported%365 == 0 {
			log.Printf("backfill solar_regions_history: %d/%d days done", imported, total)
		}
	}
	log.Printf("backfill solar_regions_history: %d days imported, %d missing from archive", imported, missing)
	return nil
}

// srsMagWords maps the spelled-out magnetic classes used in SRS files to the
// letter codes used by the live solar_regions.json feed.
var srsMagWords = map[string]string{
	"ALPHA": "A",
	"BETA":  "B",
	"GAMMA": "G",
	"DELTA": "D",
}

func srsMagClass(word string) string {
	var b strings.Builder
	for _, part := range strings.Split(strings.ToUpper(word), "-") {
		b.WriteString(srsMagWords[part]) // unknown parts contribute nothing
	}
	return b.String()
}

// importSRSDay parses section I ("Regions with Sunspots") of one SRS report
// and imports it with the observation day's timestamp. Formatting drifted
// over the years (pre-2000 files are ALL-CAPS and name the issuer
// differently), so matching is case-insensitive and column-order based.
func importSRSDay(imp *vmImporter, report string, observed time.Time) error {
	var regions, spots float64
	inSection := false
	for _, line := range strings.Split(report, "\n") {
		trimmed := strings.TrimSpace(line)
		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "I.") && strings.Contains(upper, "REGIONS WITH SUNSPOTS"):
			inSection = true
			continue
		case strings.HasPrefix(upper, "IA.") || strings.HasPrefix(upper, "II."):
			inSection = false
		}
		if !inSection || trimmed == "" || upper == "NONE" || strings.HasPrefix(upper, "NMBR") {
			continue
		}

		// Nmbr Location Lo Area Z LL NN Magtype
		fields := strings.Fields(trimmed)
		if len(fields) != 8 {
			continue
		}
		regionNum, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		area, errArea := strconv.ParseFloat(fields[3], 64)
		numSpots, errSpots := strconv.ParseFloat(fields[6], 64)

		regions++
		labels := [][2]string{
			{"region", strconv.Itoa(regionNum)}, {"location", fields[1]},
			{"spot_class", fields[4]}, {"mag_class", srsMagClass(fields[7])},
		}
		if errArea == nil {
			if err := imp.add("spaceweather_solar_region_area_millionths", labels, area, observed); err != nil {
				return err
			}
		}
		if errSpots == nil {
			spots += numSpots
			if err := imp.add("spaceweather_solar_region_spots", labels, numSpots, observed); err != nil {
				return err
			}
		}
	}
	if err := imp.add("spaceweather_solar_regions_total", nil, regions, observed); err != nil {
		return err
	}
	return imp.add("spaceweather_sunspots_total", nil, spots, observed)
}
