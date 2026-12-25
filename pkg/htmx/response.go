package htmx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

// Response headers read by the bundled htmx 4 runtime.
const (
	HeaderTrigger    = "HX-Trigger"
	HeaderRedirect   = "HX-Redirect"
	HeaderLocation   = "HX-Location"
	HeaderRefresh    = "HX-Refresh"
	HeaderRetarget   = "HX-Retarget"
	HeaderReswap     = "HX-Reswap"
	HeaderReselect   = "HX-Reselect"
	HeaderPushURL    = "HX-Push-Url"
	HeaderReplaceURL = "HX-Replace-Url"
)

// CSRFHeader is the request header security.Sessions.CSRF accepts in place of
// the csrf_token form field.
const CSRFHeader = "X-CSRF-Token"

var emptyDetail = map[string]any{}

func validTriggerEvent(event string) bool {
	return event != "" && !strings.ContainsAny(event, ",{}\"\r\n") && strings.TrimSpace(event) == event
}

func parseTriggerHeader(w http.ResponseWriter) (map[string]any, error) {
	events := map[string]any{}
	if previous := strings.TrimSpace(w.Header().Get(HeaderTrigger)); previous != "" {
		if strings.HasPrefix(previous, "{") {
			if err := json.Unmarshal([]byte(previous), &events); err != nil {
				return nil, fmt.Errorf("htmx: existing %s header: %w", HeaderTrigger, err)
			}
		} else {
			for _, name := range strings.Split(previous, ",") {
				if name = strings.TrimSpace(name); name != "" {
					events[name] = emptyDetail
				}
			}
		}
	}
	return events, nil
}

// Trigger asks htmx to dispatch events on the requesting element when the
// response arrives. Calls accumulate with TriggerDetail.
func Trigger(w http.ResponseWriter, events ...string) error {
	if len(events) == 0 {
		return nil
	}
	for _, event := range events {
		if !validTriggerEvent(event) {
			return fmt.Errorf("htmx: invalid event name %q", event)
		}
	}
	merged, err := parseTriggerHeader(w)
	if err != nil {
		return err
	}
	for name, value := range merged {
		if value == nil {
			merged[name] = emptyDetail
		}
	}
	for _, event := range events {
		merged[event] = emptyDetail
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return fmt.Errorf("htmx: encode %s detail: %w", events[0], err)
	}
	w.Header().Set(HeaderTrigger, string(encoded))
	return nil
}

// TriggerDetail adds one event to HX-Trigger with detail encoded as JSON.
// htmx passes an object detail as the event's detail and wraps any other
// value as {"value": detail}. A nil detail sends an empty detail. Events
// already set on w are kept; setting an event again replaces its detail.
func TriggerDetail(w http.ResponseWriter, event string, detail any) error {
	if !validTriggerEvent(event) {
		return fmt.Errorf("htmx: invalid event name %q", event)
	}
	events, err := parseTriggerHeader(w)
	if err != nil {
		return err
	}
	if detail == nil {
		detail = emptyDetail
	}
	events[event] = detail
	for name, value := range events {
		if value == nil {
			events[name] = emptyDetail
		}
	}
	encoded, err := json.Marshal(events) // map keys are sorted: deterministic
	if err != nil {
		return fmt.Errorf("htmx: encode %s detail: %w", event, err)
	}
	w.Header().Set(HeaderTrigger, string(encoded))
	return nil
}

// Redirect makes htmx navigate the whole page to target, a local path. It
// writes status 200, because the browser follows 3xx responses itself before
// htmx sees them. Use it instead of http.Redirect for htmx requests, such as
// after a successful form submission.
func Redirect(w http.ResponseWriter, target string) error {
	if !response.LocalPath(target) {
		return fmt.Errorf("htmx: redirect target must be a local path")
	}
	w.Header().Set(HeaderRedirect, target)
	w.WriteHeader(http.StatusOK)
	return nil
}

// Location makes htmx load target, a local path, with an htmx request and
// push it to the browser history, without a full page reload. It writes
// status 200.
func Location(w http.ResponseWriter, target string) error {
	if !response.LocalPath(target) {
		return fmt.Errorf("htmx: location target must be a local path")
	}
	w.Header().Set(HeaderLocation, target)
	w.WriteHeader(http.StatusOK)
	return nil
}

// Refresh makes htmx reload the whole page after the response.
func Refresh(w http.ResponseWriter) { w.Header().Set(HeaderRefresh, "true") }

// Retarget swaps the response into the element matching selector instead of
// the request's target.
func Retarget(w http.ResponseWriter, selector string) {
	w.Header().Set(HeaderRetarget, oneLine(selector))
}

// Reswap overrides the swap style, such as "outerHTML" or "none".
func Reswap(w http.ResponseWriter, style string) { w.Header().Set(HeaderReswap, oneLine(style)) }

// Reselect swaps only the part of the response matching selector.
func Reselect(w http.ResponseWriter, selector string) {
	w.Header().Set(HeaderReselect, oneLine(selector))
}

// PushURL pushes path, a local path, onto the browser history after the swap.
func PushURL(w http.ResponseWriter, path string) error {
	if !response.LocalPath(path) {
		return fmt.Errorf("htmx: pushed URL must be a local path")
	}
	w.Header().Set(HeaderPushURL, path)
	return nil
}

// ReplaceURL replaces the current browser history entry with path, a local
// path, after the swap.
func ReplaceURL(w http.ResponseWriter, path string) error {
	if !response.LocalPath(path) {
		return fmt.Errorf("htmx: replaced URL must be a local path")
	}
	w.Header().Set(HeaderReplaceURL, path)
	return nil
}

const csrfHeadersPrefix = `{"` + CSRFHeader + `":"`
const csrfHeadersSuffix = `"}`

const hexDigits = "0123456789abcdef"

// CSRFHeaders returns the JSON value for an hx-headers attribute that sends
// token as the X-CSRF-Token header on every htmx request. layout.Page sets it
// on <body> when Props.CSRFToken is set, so htmx writes pass the session's
// CSRF check without a hidden form field.
func CSRFHeaders(token string) string {
	var stack [128]byte
	buf := stack[:0]
	if need := len(csrfHeadersPrefix) + len(token) + len(csrfHeadersSuffix); need > len(stack) {
		buf = make([]byte, 0, need)
	}
	buf = append(buf, csrfHeadersPrefix...)
	start := 0
	for i := 0; i < len(token); {
		b := token[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			if start < i {
				buf = append(buf, token[start:i]...)
			}
			switch b {
			case '\\', '"':
				buf = append(buf, '\\', b)
			case '\n':
				buf = append(buf, '\\', 'n')
			case '\r':
				buf = append(buf, '\\', 'r')
			case '\t':
				buf = append(buf, '\\', 't')
			default:
				// Match encoding/json's HTML-safe \u00XX escaping for <, >, &, and control bytes.
				buf = append(buf, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(token[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				buf = append(buf, token[start:i]...)
			}
			buf = append(buf, `\ufffd`...)
			i += size
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				buf = append(buf, token[start:i]...)
			}
			buf = append(buf, `\u202`...)
			buf = append(buf, hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(token) {
		buf = append(buf, token[start:]...)
	}
	buf = append(buf, csrfHeadersSuffix...)
	return string(buf)
}

var oneLineReplacer = strings.NewReplacer("\r", "", "\n", "")

// oneLine drops line breaks so a value cannot split the header.
func oneLine(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return oneLineReplacer.Replace(s)
}
