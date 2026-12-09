// Package httpjson is the shared transport for the Polar and Search
// Console API clients: execute a request, cap the body, map a non-2xx
// status to "<service> returned <code>: <extracted error>", and decode
// JSON on success. Each client keeps its own request headers and error
// envelope; errText extracts that envelope's readable error from the body.
package httpjson

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// MaxBody caps a response body read by Do.
const MaxBody = 32 << 20

// Do executes req with client. A non-2xx response becomes an error naming
// service, the status code and errText(body). On success the JSON body is
// decoded into out, unless out is nil.
func Do(client *http.Client, req *http.Request, out any, service string, errText func([]byte) string) error {
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxBody))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s returned %d: %s", service, res.StatusCode, errText(body))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// TrimError is the shared error fallback: the body trimmed of surrounding
// space, capped at 300 characters.
func TrimError(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
