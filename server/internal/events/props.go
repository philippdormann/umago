package events

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

// Limits for stored event properties.
const (
	maxProps     = 20
	maxPropKey   = 100
	maxPropValue = 500

	// DefaultMaxPropsBytes caps the raw JSON property payload of one hit.
	// Anything larger is dropped unparsed: an event property is a small label
	// for a breakdown, not a place to park documents.
	DefaultMaxPropsBytes = 8 << 10
)

type prop struct {
	key  string
	sval string
	nval *float64
}

// flattenProps turns a property map into storable rows: nested objects
// flatten with dot keys (two levels), arrays stringify, numbers keep a
// numeric value alongside their text. Keys sort for determinism.
func flattenProps(v map[string]any) []prop {
	out := []prop{}
	var walk func(prefix string, m map[string]any, depth int)
	walk = func(prefix string, m map[string]any, depth int) {
		for _, k := range sortedKeys(m) {
			if len(out) >= maxProps {
				return
			}
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			if key == "" {
				continue
			}
			if len(key) > maxPropKey {
				key = key[:maxPropKey]
			}
			out = append(out, propValue(key, m[k], depth)...)
		}
	}
	walk("", v, 0)
	return out
}

// FlatProp is one property row ready to be stored in event_data.
type FlatProp struct {
	Key  string
	SVal string
	NVal *float64
}

// FlattenProps applies the storage limits to a property map. It exposes the
// same flattening the writer uses so other writers (imports) stay consistent.
func FlattenProps(v map[string]any) []FlatProp {
	flat := flattenProps(v)
	out := make([]FlatProp, 0, len(flat))
	for _, p := range flat {
		out = append(out, FlatProp{Key: p.key, SVal: p.sval, NVal: p.nval})
	}
	return out
}

// Scalar renders a JSON value as the label string used for event
// properties: strings pass through untrimmed (stored labels keep their
// spacing), numbers and bools use their plain form, everything else is
// JSON-encoded, and nil or unencodable values render empty. Callers that
// need trimmed fields trim the result themselves.
func Scalar(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func propValue(key string, v any, depth int) []prop {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if len(t) > maxPropValue {
			t = t[:maxPropValue]
		}
		return []prop{{key: key, sval: t}}
	case bool:
		return []prop{{key: key, sval: strconv.FormatBool(t)}}
	case float64:
		s := strconv.FormatFloat(t, 'f', -1, 64)
		if len(s) > maxPropValue {
			s = s[:maxPropValue]
		}
		n := t
		return []prop{{key: key, sval: s, nval: &n}}
	case json.Number:
		s := t.String()
		if len(s) > maxPropValue {
			s = s[:maxPropValue]
		}
		p := prop{key: key, sval: s}
		if f, err := t.Float64(); err == nil {
			p.nval = &f
		}
		return []prop{p}
	case map[string]any:
		if depth >= 2 {
			return nil
		}
		out := []prop{}
		for _, k := range sortedKeys(t) {
			if len(out) >= maxProps {
				break
			}
			key2 := key + "." + k
			if len(key2) > maxPropKey {
				key2 = key2[:maxPropKey]
			}
			out = append(out, propValue(key2, t[k], depth+1)...)
		}
		return out
	default:
		b, err := json.Marshal(t)
		if err != nil || len(b) > maxPropValue {
			return nil
		}
		return []prop{{key: key, sval: string(b)}}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Visit returns the visitor's current visit id, rotating to a new one after
// VisitTimeout of inactivity. It reads one indexed row per call; the writer
// batch refreshes last_at, so steady traffic never rotates.
func Visit(ctx context.Context, db *database.DB, siteID, visitor string, now time.Time) (string, error) {
	if visitor == "" {
		return "", nil
	}
	at := ids.Format(now)
	var id, last string
	err := db.QueryRowContext(ctx, `SELECT visit_id, last_at FROM visits WHERE site_id = ? AND visitor = ?`, siteID, visitor).Scan(&id, &last)
	if err == nil && id != "" {
		if t, perr := ids.Parse(last); perr == nil && now.Sub(t) < VisitTimeout {
			return id, nil
		}
	}
	id = ids.New("vst")
	_, err = db.ExecContext(ctx, `INSERT INTO visits (site_id, visitor, visit_id, started_at, last_at) VALUES (?,?,?,?,?)
		ON CONFLICT(site_id, visitor) DO UPDATE SET visit_id = excluded.visit_id, started_at = excluded.started_at, last_at = excluded.last_at`,
		siteID, visitor, id, at, at)
	if err != nil {
		return "", err
	}
	return id, nil
}

// PropsOptions bounds and filters what ParseProps keeps. The zero value is
// safe: DefaultMaxPropsBytes and every key allowed.
type PropsOptions struct {
	// MaxBytes caps the raw JSON payload; larger payloads are dropped whole.
	// Zero means DefaultMaxPropsBytes.
	MaxBytes int
	// AllowedKeys, when non-empty, keeps only these property paths. An entry
	// allows that key and everything nested below it: "plan" keeps plan,
	// "meta" keeps meta.*, and "meta.src" keeps just that leaf. Paths are
	// dotted, matching the keys stored in event_data.
	AllowedKeys []string
}

// ParseProps decodes the raw property payload of a collect hit. It minimises
// on purpose: oversized JSON is dropped unparsed, and opt.AllowedKeys can
// narrow the payload to the properties the dashboard actually queries. Only
// what survives here is flattened into event_data rows.
func ParseProps(raw []byte, opt PropsOptions) map[string]any {
	limit := opt.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxPropsBytes
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" || len(raw) > limit {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if len(opt.AllowedKeys) > 0 {
		m = filterProps(m, opt.AllowedKeys)
	}
	return m
}

// filterProps keeps only allowed paths while preserving the object shape, so
// the normal flattening still applies. It returns nil when nothing survives.
func filterProps(m map[string]any, allowed []string) map[string]any {
	keep := make(map[string]struct{}, len(allowed))
	for _, k := range allowed {
		if k = strings.TrimSpace(k); k != "" {
			keep[k] = struct{}{}
		}
	}
	if len(keep) == 0 {
		return m
	}
	out := filterAt(m, keep, "")
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterAt(m map[string]any, allowed map[string]struct{}, prefix string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if child, ok := v.(map[string]any); ok {
			if sub := filterAt(child, allowed, path); len(sub) > 0 {
				out[k] = sub
			}
			continue
		}
		if allowedPath(path, allowed) {
			out[k] = v
		}
	}
	return out
}

// allowedPath reports whether path, or one of its dotted parents, is allowed.
func allowedPath(path string, allowed map[string]struct{}) bool {
	for {
		if _, ok := allowed[path]; ok {
			return true
		}
		i := strings.LastIndexByte(path, '.')
		if i < 0 {
			return false
		}
		path = path[:i]
	}
}
