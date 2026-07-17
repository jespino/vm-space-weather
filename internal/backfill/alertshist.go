package backfill

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"regexp"
	"time"

	"github.com/jlaffaye/ftp"
)

// SWPC's alert archive lives on its FTP server only (the host is not
// reachable over HTTP/HTTPS): yearly zips of monthly HTML pages for
// 2002-2014, then plain monthly HTML files from 2015 onwards. Each page
// holds the same message bodies as the live alerts.json, so the same
// message-code extraction applies. Only the last-issued-timestamp metric is
// backfilled; reconstructing the rolling 24h counter historically would
// produce a misleading series.
const (
	alertsFTPHost = "ftp.swpc.noaa.gov:21"
	alertsFTPDir  = "pub/alerts"
)

var (
	alertsEarliest  = time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)
	alertsZipsUntil = 2014 // yearly zips through 2014, monthly HTML after

	alertMessageCodeRe = regexp.MustCompile(`Space Weather Message Code: ([A-Z0-9]+)`)
	alertIssueTimeRe   = regexp.MustCompile(`Issue Time: (\d{4} [A-Za-z]{3} \d{2} \d{4} UTC)`)
	htmlTagRe          = regexp.MustCompile(`<[^>]*>`)
)

func backfillAlertsHistory(ctx context.Context, imp *vmImporter, from, to time.Time) error {
	from, to, ok := clampRange(from, to, alertsEarliest, time.Now().UTC())
	if !ok {
		return nil
	}

	conn, err := ftp.Dial(alertsFTPHost, ftp.DialWithContext(ctx), ftp.DialWithTimeout(30*time.Second))
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", alertsFTPHost, err)
	}
	defer conn.Quit()
	if err := conn.Login("anonymous", "anonymous"); err != nil {
		return fmt.Errorf("FTP login: %w", err)
	}

	fetch := func(name string) ([]byte, error) {
		r, err := conn.Retr(alertsFTPDir + "/" + name)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}

	for year := from.Year(); year <= to.Year() && year <= alertsZipsUntil; year++ {
		data, err := fetch(fmt.Sprintf("alerts_%d.zip", year))
		if err != nil {
			return fmt.Errorf("alerts_%d.zip: %w", year, err)
		}
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return fmt.Errorf("alerts_%d.zip: %w", year, err)
		}
		n := 0
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return fmt.Errorf("alerts_%d.zip: %s: %w", year, f.Name, err)
			}
			page, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return fmt.Errorf("alerts_%d.zip: %s: %w", year, f.Name, err)
			}
			added, err := importAlertsPage(imp, string(page), from, to)
			if err != nil {
				return err
			}
			n += added
		}
		log.Printf("backfill alerts_history: %d: %d alerts", year, n)
	}

	firstMonth := monthStart(from)
	if firstMonth.Year() <= alertsZipsUntil {
		firstMonth = time.Date(alertsZipsUntil+1, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	for month := firstMonth; !month.After(to); month = month.AddDate(0, 1, 0) {
		page, err := fetch(fmt.Sprintf("alerts_%s.html", month.Format("200601")))
		if err != nil {
			// The current month's page can trail by a bit; missing files
			// near the end of the range are not fatal.
			log.Printf("backfill alerts_history: %s: %v (skipping)", month.Format("2006-01"), err)
			continue
		}
		n, err := importAlertsPage(imp, string(page), from, to)
		if err != nil {
			return err
		}
		log.Printf("backfill alerts_history: %s: %d alerts", month.Format("2006-01"), n)
	}
	return nil
}

// importAlertsPage extracts every alert message from one archive HTML page.
// Old pages sometimes put a whole message on one line, so messages are
// delimited by their "Space Weather Message Code:" header, not by lines.
func importAlertsPage(imp *vmImporter, page string, from, to time.Time) (int, error) {
	text := html.UnescapeString(htmlTagRe.ReplaceAllString(page, "\n"))
	codes := alertMessageCodeRe.FindAllStringSubmatchIndex(text, -1)
	added := 0
	for i, loc := range codes {
		end := len(text)
		if i+1 < len(codes) {
			end = codes[i+1][0]
		}
		message := text[loc[0]:end]
		code := text[loc[2]:loc[3]]
		m := alertIssueTimeRe.FindStringSubmatch(message)
		if m == nil {
			continue
		}
		t, err := time.Parse("2006 Jan 02 1504 UTC", m[1])
		if err != nil || t.Before(from) || t.After(to) {
			continue
		}
		labels := [][2]string{{"code", code}}
		if err := imp.add("spaceweather_alert_last_issued_timestamp_seconds", labels, float64(t.Unix()), t); err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}
