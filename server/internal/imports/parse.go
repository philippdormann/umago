package imports

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/philippdormann/umago/server/internal/events"
)

// Bounds for one upload and one job. Uploads are copied to a temporary file
// in bounded chunks; parsers then stream from that file and never hold more
// than a row (or one 200-event batch) in memory.
const (
	MaxUploadBytes  int64 = 100 << 20
	MaxZipEntrySize int64 = 100 << 20
	// MaxZipTotalBytes caps cumulative decompressed bytes across all
	// entries: the upload cap bounds compressed size, and a zip of
	// highly compressible entries could otherwise expand far past it
	// while producing zero counted rows.
	MaxZipTotalBytes int64 = 200 << 20
	MaxZipEntries          = 50
	MaxRows                = 100000
	MaxPerRow              = 2000
	MaxPreviewRows         = 5
)

// errStop ends a walk after a cap is hit without treating that as a failure.
var errStop = errors.New("import row cap reached")

// Format identifies one of the supported export layouts.
type Format string

const (
	FormatUmami           Format = "umami"
	FormatPlausible       Format = "plausible"
	FormatSimpleAnalytics Format = "simpleanalytics"
	FormatGoatCounter     Format = "goatcounter"
)

var formats = []Format{FormatUmami, FormatPlausible, FormatSimpleAnalytics, FormatGoatCounter}

// ParseFormat accepts the id used by the API and UI.
func ParseFormat(raw string) (Format, error) {
	f := Format(strings.ToLower(strings.TrimSpace(raw)))
	for _, known := range formats {
		if f == known {
			return f, nil
		}
	}
	return "", fmt.Errorf("%w: unknown format %q", ErrInvalid, raw)
}

// Label is the human-facing name of a format (also used in API previews).
func (f Format) Label() string {
	switch f {
	case FormatUmami:
		return "Umami"
	case FormatPlausible:
		return "Plausible"
	case FormatSimpleAnalytics:
		return "SimpleAnalytics"
	case FormatGoatCounter:
		return "GoatCounter"
	default:
		return string(f)
	}
}

// rawRow is the normalised intermediate representation a parser hands to the
// mapper. Fields are strings so JSON and CSV share one mapping path.
type rawRow struct {
	At          time.Time
	TimeRaw     string
	URLRaw      string
	HostRaw     string
	TitleRaw    string
	RefRaw      string
	CountryRaw  string
	RegionRaw   string
	LangRaw     string
	BrowserRaw  string
	OSRaw       string
	DeviceRaw   string
	TagRaw      string
	KindRaw     string
	NameRaw     string
	PropsRaw    string
	VisitorRaw  string
	UTMSource   string
	UTMMedium   string
	UTMCampaign string
	UTMContent  string
	UTMTerm     string
	AdTags      map[string]string
	Count       int
	Visitors    int
}

// WalkStats describes how much of a file was read.
type WalkStats struct {
	Rows      int
	Truncated bool
	Files     int
}

// canon reduces a header or JSON key to a lookup name: lower-case letters
// and digits only, so "event_name", "Event-Name" and "eventName" agree.
func canon(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// fieldAliases maps common export column names onto rawRow fields. Several
// aliases can feed the same field; the first non-empty one wins.
var fieldAliases = map[string]string{
	"time": "time", "date": "time", "datetime": "time", "timestamp": "time", "createdat": "time", "created": "time", "day": "time", "at": "time", "occurredat": "time", "start": "time", "starttime": "time", "hour": "time", "minute": "time",
	"url": "url", "page": "url", "path": "url", "uri": "url", "pageurl": "url", "fullurl": "url", "location": "url", "link": "url", "requesturi": "url",
	"hostname": "host", "host": "host", "domain": "host", "site": "host", "website": "host",
	"title": "title", "pagetitle": "title", "name": "name",
	"referrer": "ref", "ref": "ref", "referer": "ref", "referrerurl": "ref", "referrer_source": "ref", "referrersource": "ref", "source": "ref", "from": "ref", "origin": "ref",
	"country": "country", "countrycode": "country", "countrycodealpha2": "country", "cc": "country", "country_name": "country", "countryname": "country",
	"region": "region", "city": "region", "subdivision1": "region", "subdivision": "region", "state": "region",
	"language": "language", "lang": "language", "locale": "language",
	"browser": "browser", "browsername": "browser", "ua": "browser", "useragent": "browser",
	"os": "os", "operatingsystem": "os", "platform": "os",
	"device": "device", "devicetype": "device", "screen": "device",
	"tag": "tag", "tags": "tag",
	"eventtype": "kind", "type": "kind", "kind": "kind", "eventkind": "kind",
	"eventname": "eventname", "event": "eventname",
	"props": "props", "data": "props", "properties": "props", "eventdata": "props",
	"visitorid": "visitor", "sessionid": "visitor", "distinctid": "visitor", "userid": "visitor", "visitor": "visitor", "session": "visitor", "uuid": "visitor", "id": "visitor",
	"utm_source": "utmsource", "utmsource": "utmsource", "utm": "utmsource",
	"utm_medium": "utmmedium", "utmmedium": "utmmedium", "medium": "utmmedium",
	"utm_campaign": "utmcampaign", "utmcampaign": "utmcampaign", "campaign": "utmcampaign",
	"utm_content": "utmcontent", "utmcontent": "utmcontent",
	"utm_term": "utmterm", "utmterm": "utmterm", "term": "utmterm",
	"gclid": "gclid", "fbclid": "fbclid", "msclkid": "msclkid", "ttclid": "ttclid", "li_fat_id": "lifatid", "lifatid": "lifatid", "twclid": "twclid",
}

// adCols are the click-id columns mapped into rawRow.AdTags.
var adCols = []string{"gclid", "fbclid", "msclkid", "ttclid", "lifatid", "twclid"}

// setField stores the first non-empty value for a canonical field.
func setField(fields map[string]string, key, value string) {
	if value == "" {
		return
	}
	if _, ok := fields[key]; !ok {
		fields[key] = value
	}
}

// normaliseFields turns a header/value pair into canonical fields.
func normaliseFields(keys, values []string) map[string]string {
	out := make(map[string]string, len(keys))
	for i, k := range keys {
		if i >= len(values) {
			break
		}
		field, ok := fieldAliases[canon(k)]
		if !ok {
			field = canon(k)
		}
		setField(out, field, strings.TrimSpace(values[i]))
	}
	return out
}

// jsonFields flattens one JSON object to canonical fields. Keys are sorted
// so two equivalent rows always pick the same value when several aliases
// (e.g. session_id and distinct_id) feed one field; that keeps dedupe keys
// stable across imports.
func jsonFields(m map[string]any) map[string]string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	values := make([]string, 0, len(keys))
	for _, k := range keys {
		values = append(values, events.Scalar(m[k]))
	}
	return normaliseFields(keys, values)
}

// get returns the first non-empty field of the list.
func get(fields map[string]string, names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(fields[n]); v != "" {
			return v
		}
	}
	return ""
}

func atoi(raw string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(raw))
	if n < 0 {
		return 0
	}
	return n
}

var timeLayouts = []string{
	time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02",
	"02/Jan/2006:15:04:05 -0700", "Jan 2, 2006 at 3:04pm",
}

// parseTime accepts the timestamp shapes the four exports use, including
// Unix seconds and milliseconds, and returns UTC.
func parseTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if n > 1e12 { // milliseconds
			return time.UnixMilli(n).UTC(), true
		}
		if n > 1e9 { // seconds
			return time.Unix(n, 0).UTC(), true
		}
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 1e12 {
		return time.UnixMilli(int64(f)).UTC(), true
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// newRawRow maps canonical fields and format quirks into a rawRow.
func newRawRow(fields map[string]string, format Format) rawRow {
	r := rawRow{
		TimeRaw: get(fields, "time"), URLRaw: get(fields, "url"), HostRaw: get(fields, "host"),
		TitleRaw: get(fields, "title"), RefRaw: get(fields, "ref"), CountryRaw: get(fields, "country"),
		RegionRaw: get(fields, "region"), LangRaw: get(fields, "language"), BrowserRaw: get(fields, "browser"),
		OSRaw: get(fields, "os"), DeviceRaw: get(fields, "device"), TagRaw: get(fields, "tag"),
		KindRaw: get(fields, "kind"), NameRaw: get(fields, "eventname"), PropsRaw: get(fields, "props"),
		VisitorRaw: get(fields, "visitor"), UTMSource: get(fields, "utmsource"), UTMMedium: get(fields, "utmmedium"),
		UTMCampaign: get(fields, "utmcampaign"), UTMContent: get(fields, "utmcontent"), UTMTerm: get(fields, "utmterm"),
		Count: 1, Visitors: 1,
	}
	r.At, _ = parseTime(r.TimeRaw)
	for _, k := range adCols {
		if v := get(fields, k); v != "" {
			if r.AdTags == nil {
				r.AdTags = map[string]string{}
			}
			r.AdTags[k] = v
		}
	}
	// Aggregated exports carry a count; event-level exports do not.
	count := get(fields, "count", "views", "pageviews", "pv")
	if count == "" {
		count = get(fields, "visitors")
	}
	if n := atoi(count); n > 0 {
		r.Count = n
	}
	if n := atoi(get(fields, "visitors")); n > 0 {
		r.Visitors = n
	}
	if r.Count > MaxPerRow {
		r.Count = MaxPerRow
	}
	if r.Visitors > r.Count {
		r.Visitors = r.Count
	}
	// An Umami event_type is numeric: 1 is a page view, 2 a custom event.
	if format == FormatUmami {
		switch strings.TrimSpace(r.KindRaw) {
		case "1", "pageview", "page_view":
			r.KindRaw = "pageview"
		case "2", "3", "event", "custom":
			r.KindRaw = "event"
		}
	}
	if r.KindRaw == "" {
		if r.NameRaw != "" {
			r.KindRaw = "event"
		} else {
			r.KindRaw = "pageview"
		}
	}
	return r
}

// walkFile streams JSON, CSV, JSON Lines or the JSON/CSV members of a ZIP.
func walkFile(ctx context.Context, path, filename string, format Format, fn func(rawRow) error) (WalkStats, error) {
	var st WalkStats
	advance := func(r rawRow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if st.Rows >= MaxRows {
			st.Truncated = true
			return errStop
		}
		st.Rows++
		return fn(r)
	}
	f, err := os.Open(path)
	if err != nil {
		return st, err
	}
	magic := make([]byte, 4)
	n, _ := f.Read(magic)
	_ = f.Close()
	zipped := string(magic[:n]) == "PK\x03\x04" || strings.EqualFold(filepath.Ext(filename), ".zip")
	if zipped {
		return walkZip(ctx, path, format, advance, &st)
	}
	f, err = os.Open(path)
	if err != nil {
		return st, err
	}
	defer f.Close()
	kind := sourceKind(path)
	if kind == "csv" {
		return st, walkCSV(f, filename, format, advance)
	}
	return st, walkJSON(f, format, advance)
}

// sourceKind guesses a member's encoding from its first byte, so a JSON
// export named .csv (or the other way round) still parses correctly.
func sourceKind(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "json"
	}
	defer f.Close()
	var b [512]byte
	n, _ := f.Read(b[:])
	trimmed := bytes.TrimSpace(b[:n])
	if len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') {
		return "json"
	}
	return "csv"
}

// canonicalField resolves an alias before falling back to the raw key.
func canonicalField(key string) string {
	k := canon(key)
	if field, ok := fieldAliases[k]; ok {
		return field
	}
	return k
}

func walkZip(ctx context.Context, path string, format Format, fn func(rawRow) error, st *WalkStats) (WalkStats, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return *st, fmt.Errorf("invalid zip: %w", err)
	}
	defer zr.Close()
	var decompressed int64
	budgeted := func(r io.Reader) io.Reader {
		return &zipBudgetReader{r: r, total: &decompressed}
	}
	for _, entry := range zr.File {
		if st.Files >= MaxZipEntries {
			st.Truncated = true
			break
		}
		if entry.FileInfo().IsDir() || st.Truncated {
			continue
		}
		name := entry.Name
		if strings.Contains(name, "/") {
			name = name[strings.LastIndex(name, "/")+1:]
		}
		if strings.HasPrefix(name, ".") || (!strings.EqualFold(filepath.Ext(name), ".csv") && !strings.EqualFold(filepath.Ext(name), ".json") && !strings.EqualFold(filepath.Ext(name), ".tsv") && !strings.EqualFold(filepath.Ext(name), ".ndjson")) {
			continue
		}
		if entry.UncompressedSize64 > uint64(MaxZipEntrySize) {
			continue // refuse a zip bomb by skipping oversized members
		}
		rc, err := entry.Open()
		if err != nil {
			return *st, err
		}
		st.Files++
		limited := budgeted(io.LimitReader(rc, MaxZipEntrySize+1))
		if strings.EqualFold(filepath.Ext(name), ".csv") || strings.EqualFold(filepath.Ext(name), ".tsv") {
			err = walkCSV(limited, name, format, fn)
		} else {
			err = walkJSON(limited, format, fn)
		}
		rc.Close()
		if err != nil && !errors.Is(err, errStop) {
			return *st, err
		}
		if errors.Is(err, errStop) {
			return *st, nil
		}
	}
	return *st, nil
}

// zipBudgetReader counts decompressed bytes across zip entries and
// stops the walk once the cumulative budget is exhausted.
type zipBudgetReader struct {
	r     io.Reader
	total *int64
}

func (b *zipBudgetReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	*b.total += int64(n)
	if *b.total > MaxZipTotalBytes {
		return n, errStop
	}
	return n, err
}

// walkCSV reads one record at a time; a malformed line is skipped rather
// than aborting an otherwise useful export.
func walkCSV(r io.Reader, filename string, format Format, fn func(rawRow) error) error {
	rd := csv.NewReader(bufio.NewReaderSize(r, 64<<10))
	rd.FieldsPerRecord = -1
	rd.LazyQuotes = true
	if strings.EqualFold(filepath.Ext(filename), ".tsv") {
		rd.Comma = '\t'
	}
	header, err := rd.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	for {
		rec, err := rd.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if _, ok := err.(*csv.ParseError); ok {
				continue
			}
			return err
		}
		if err := fn(newRawRow(normaliseFields(header, rec), format)); err != nil {
			return err
		}
	}
}

// walkJSON handles a top-level array, a wrapper object whose values are
// arrays, and newline-delimited objects. It reads one row at a time.
func walkJSON(r io.Reader, format Format, fn func(rawRow) error) error {
	dec := json.NewDecoder(bufio.NewReaderSize(r, 64<<10))
	tok, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return errors.New("JSON export must be an array or object")
	}
	switch delim {
	case '[':
		return decodeArray(dec, nil, format, fn)
	case '{':
		return walkObject(dec, format, fn)
	}
	return errors.New("JSON export must be an array or object")
}

// walkObject consumes a top-level object. Scalar keys (metadata such as a
// site id) are collected into base and merged into every array row that
// follows them. An object with no arrays is itself one row, and any further
// objects are JSON Lines rows.
func walkObject(dec *json.Decoder, format Format, fn func(rawRow) error) error {
	base := map[string]string{}
	arrays := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key := fmt.Sprint(keyTok)
		valueTok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := valueTok.(json.Delim); ok {
			switch d {
			case '[':
				arrays++
				if err := decodeArray(dec, base, format, fn); err != nil {
					return err
				}
			case '{':
				nested, err := readObject(dec)
				if err != nil {
					return err
				}
				for k, v := range jsonFields(nested) {
					setField(base, k, v)
				}
			default:
				return errors.New("unexpected JSON value")
			}
			continue
		}
		setField(base, canonicalField(key), strings.TrimSpace(events.Scalar(valueTok)))
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return err
	}
	if arrays == 0 {
		if err := fn(newRawRow(base, format)); err != nil {
			return err
		}
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("invalid JSON line: %w", err)
			}
			if err := fn(newRawRow(jsonFields(m), format)); err != nil {
				return err
			}
		}
	}
	return nil
}

// skipValue consumes tokens until the matching close delimiter. The '[' or
// '{' that opened the value has already been read.
func skipValue(dec *json.Decoder, close json.Delim) error {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				if err := skipValue(dec, '}'); err != nil {
					return err
				}
			case '[':
				if err := skipValue(dec, ']'); err != nil {
					return err
				}
			}
		}
	}
	_, err := dec.Token()
	return err
}

// decodeArray consumes an already-opened '[' and yields one row per object.
func decodeArray(dec *json.Decoder, base map[string]string, format Format, fn func(rawRow) error) error {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' {
				m, err := readObject(dec)
				if err != nil {
					return err
				}
				fields := make(map[string]string, len(base)+len(m))
				for k, v := range base {
					fields[k] = v
				}
				for k, v := range jsonFields(m) {
					setField(fields, k, v)
				}
				if err := fn(newRawRow(fields, format)); err != nil {
					return err
				}
			} else if d == '[' {
				if err := skipValue(dec, ']'); err != nil {
					return err
				}
			}
		}
	}
	_, err := dec.Token() // closing bracket
	return err
}

// readObject consumes the body of an already-opened '{' into a map.
func readObject(dec *json.Decoder) (map[string]any, error) {
	m := map[string]any{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		m[fmt.Sprint(keyTok)] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return m, nil
}
