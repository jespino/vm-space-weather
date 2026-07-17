package backfill

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// NASA's high-resolution OMNI dataset merges Wind/ACE/Geotail/IMP-8
// measurements, time-shifted to the bow shock nose, at 1-minute cadence from
// 1981 onwards (~2-4 weeks behind real time). It is served as fixed-column
// monthly ASCII files; the layout is documented in
// https://spdf.gsfc.nasa.gov/pub/data/omni/high_res_omni/hroformat.txt
// The originating spacecraft is recorded per record, so the same
// per-satellite labels as the live RTSW feed apply (although OMNI's sources
// are Wind/ACE, not the ACE/DSCOVR/IMAP/SWFO set SWPC uses live).
const omniBase = "https://spdf.gsfc.nasa.gov/pub/data/omni/high_res_omni/monthly_1min/"

var omniEarliest = time.Date(1981, 1, 1, 0, 0, 0, 0, time.UTC)

// omniSpacecraft maps OMNI spacecraft ID codes (hroformat.txt footnote D,
// plus 52 = Wind definitive used by the modified dataset) to names.
var omniSpacecraft = map[int]string{
	50: "IMP-8",
	51: "Wind",
	52: "Wind",
	60: "Geotail",
	71: "ACE",
}

const omniFillID = 99

// omniField pairs a column index with the column's fill value (derived from
// its Fortran field width, e.g. F8.2 -> 9999.99).
type omniField struct {
	col  int
	fill float64
}

var (
	omniBt      = omniField{13, 9999.99}
	omniBxGSM   = omniField{14, 9999.99} // Bx is identical in GSE and GSM
	omniByGSM   = omniField{17, 9999.99}
	omniBzGSM   = omniField{18, 9999.99}
	omniSpeed   = omniField{21, 99999.9}
	omniDensity = omniField{25, 999.99}
	omniTemp    = omniField{26, 9999999.0}
)

func (f omniField) value(fields []string) (float64, bool) {
	if f.col >= len(fields) {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[f.col], 64)
	if err != nil || v >= f.fill {
		return 0, false
	}
	return v, true
}

func backfillOMNI(ctx context.Context, client *http.Client, imp *vmImporter, from, to time.Time) error {
	from, to, ok := clampRange(from, to, omniEarliest, time.Now().UTC())
	if !ok {
		return nil
	}
	for month := monthStart(from); !month.After(to); month = month.AddDate(0, 1, 0) {
		url := fmt.Sprintf("%somni_min%s.asc", omniBase, month.Format("200601"))
		body, err := fetchBody(ctx, client, url)
		if err != nil {
			// OMNI publishes with a few weeks' lag; the newest month may
			// not exist yet.
			if isNotFound(err) {
				log.Printf("backfill solar_wind_history: %s not published yet, stopping", month.Format("2006-01"))
				break
			}
			return err
		}
		n, err := importOMNIMonth(imp, body, from, to)
		if err != nil {
			return err
		}
		log.Printf("backfill solar_wind_history: %s: %d samples", month.Format("2006-01"), n)
	}
	return nil
}

func importOMNIMonth(imp *vmImporter, body []byte, from, to time.Time) (int, error) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1024), 1024*1024)
	added := 0
	before := imp.total
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 27 {
			continue
		}
		year, err1 := strconv.Atoi(fields[0])
		doy, err2 := strconv.Atoi(fields[1])
		hour, err3 := strconv.Atoi(fields[2])
		minute, err4 := strconv.Atoi(fields[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		t := time.Date(year, 1, 1, hour, minute, 0, 0, time.UTC).AddDate(0, 0, doy-1)
		if t.Before(from) || t.After(to) {
			continue
		}

		if sat, ok := omniSatellite(fields[4]); ok {
			labels := [][2]string{{"satellite", sat}}
			if v, ok := omniBt.value(fields); ok {
				if err := imp.add("spaceweather_imf_bt_nanotesla", labels, v, t); err != nil {
					return added, err
				}
			}
			for component, f := range map[string]omniField{"bx": omniBxGSM, "by": omniByGSM, "bz": omniBzGSM} {
				if v, ok := f.value(fields); ok {
					l := [][2]string{{"satellite", sat}, {"component", component}}
					if err := imp.add("spaceweather_imf_gsm_nanotesla", l, v, t); err != nil {
						return added, err
					}
				}
			}
		}
		if sat, ok := omniSatellite(fields[5]); ok {
			labels := [][2]string{{"satellite", sat}}
			for metric, f := range map[string]omniField{
				"spaceweather_solar_wind_speed_km_per_s":     omniSpeed,
				"spaceweather_solar_wind_density_per_cm3":    omniDensity,
				"spaceweather_solar_wind_temperature_kelvin": omniTemp,
			} {
				if v, ok := f.value(fields); ok {
					if err := imp.add(metric, labels, v, t); err != nil {
						return added, err
					}
				}
			}
		}
	}
	return imp.total - before, sc.Err()
}

func omniSatellite(field string) (string, bool) {
	id, err := strconv.Atoi(field)
	if err != nil || id == omniFillID {
		return "", false
	}
	if name, ok := omniSpacecraft[id]; ok {
		return name, true
	}
	return fmt.Sprintf("ID-%d", id), true
}
