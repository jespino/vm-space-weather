package backfill

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// vmImporter batches samples in Prometheus exposition format and POSTs them
// to VictoriaMetrics' import endpoint.
type vmImporter struct {
	url     string
	client  *http.Client
	ctx     context.Context
	buf     bytes.Buffer
	lines   int
	total   int
	skipped int
}

func (w *vmImporter) add(metric string, labels [][2]string, value float64, t time.Time) error {
	// VictoriaMetrics rejects timestamps below 0 (before 1970-01-01) no
	// matter the retention, so don't count them as imported.
	if t.UnixMilli() < 0 {
		w.skipped++
		return nil
	}
	w.buf.WriteString(metric)
	if len(labels) > 0 {
		w.buf.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				w.buf.WriteByte(',')
			}
			w.buf.WriteString(l[0])
			w.buf.WriteString(`="`)
			w.buf.WriteString(escapeLabelValue(l[1]))
			w.buf.WriteByte('"')
		}
		w.buf.WriteByte('}')
	}
	w.buf.WriteByte(' ')
	w.buf.WriteString(strconv.FormatFloat(value, 'g', -1, 64))
	w.buf.WriteByte(' ')
	w.buf.WriteString(strconv.FormatInt(t.UnixMilli(), 10))
	w.buf.WriteByte('\n')
	w.lines++
	w.total++
	if w.lines >= 10000 {
		return w.flush()
	}
	return nil
}

func (w *vmImporter) flush() error {
	if w.lines == 0 {
		return nil
	}
	req, err := http.NewRequestWithContext(w.ctx, http.MethodPost,
		w.url+"/api/v1/import/prometheus", bytes.NewReader(w.buf.Bytes()))
	if err != nil {
		return err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("import returned status %s", resp.Status)
	}
	w.buf.Reset()
	w.lines = 0
	return nil
}

func escapeLabelValue(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(s)
}
