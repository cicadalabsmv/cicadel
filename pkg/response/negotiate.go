package response

import (
	"iter"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// Negotiate selects the best media type from offers according to the request's
// Accept header (RFC 9110 §12.5.1).
//
// Offers should be bare media types such as "text/html" or "application/json".
// When the request omits Accept (or sends an empty header), the first valid
// offer is selected. Exact matches beat subtype wildcards ("text/*"), which
// beat "*/*". An explicit q=0 at a higher specificity rejects an offer even
// when a broader wildcard allows it. Ties break by higher quality value, then
// higher specificity, then offer order.
func Negotiate(r *http.Request, offers ...string) (string, bool) {
	if len(offers) == 0 {
		return "", false
	}
	// Zero-allocation fast path for the common single-offer case (e.g. Accepts(r, "application/json")).
	if len(offers) == 1 {
		offer := offers[0]
		major, sub, ok := parseBareMediaType(offer)
		if !ok || major == "*" || sub == "*" {
			return "", false
		}
		acceptVals := r.Header["Accept"]
		if len(acceptVals) == 0 {
			return offer, true
		}
		if len(acceptVals) == 1 {
			v := trimOWS(acceptVals[0])
			if v == "" || v == "*/*" {
				return offer, true
			}
			if strings.IndexByte(v, ',') < 0 && strings.IndexByte(v, ';') < 0 {
				if strings.EqualFold(v, offer) {
					return offer, true
				}
				if len(v) == len(major)+2 && v[len(major)] == '/' && v[len(major)+1] == '*' && strings.EqualFold(v[:len(major)], major) {
					return offer, true
				}
				// Single simple range that did not match this offer.
				if _, _, valid := parseBareMediaType(v); valid {
					return "", false
				}
			}
		}
	}

	type parsedOffer struct {
		raw   string
		major string
		sub   string
		best  acceptRange
	}
	var offerBuf [4]parsedOffer
	validOffers := offerBuf[:0]
	if len(offers) > len(offerBuf) {
		validOffers = make([]parsedOffer, 0, len(offers))
	}
	for _, raw := range offers {
		major, sub, ok := parseBareMediaType(raw)
		if !ok || major == "*" || sub == "*" {
			continue
		}
		validOffers = append(validOffers, parsedOffer{raw: raw, major: major, sub: sub})
	}
	if len(validOffers) == 0 {
		return "", false
	}

	acceptVals := r.Header["Accept"]
	hasNonEmpty := false
	for _, line := range acceptVals {
		if trimOWS(line) != "" {
			hasNonEmpty = true
			break
		}
	}
	if !hasNonEmpty {
		return validOffers[0].raw, true
	}

	// Keep one match per server offer, independent of how many ranges
	// the client sends across repeated Accept fields.
	for ar := range acceptRanges(acceptVals) {
		for i := range validOffers {
			o := &validOffers[i]
			if ar.major != "*" && ar.major != o.major || ar.sub != "*" && ar.sub != o.sub {
				continue
			}
			// A more specific q=0 must override a broader wildcard.
			if ar.specificity > o.best.specificity ||
				ar.specificity == o.best.specificity && (ar.paramCount > o.best.paramCount ||
					ar.paramCount == o.best.paramCount && ar.q > o.best.q) {
				o.best = ar
			}
		}
	}

	bestIdx := -1
	bestQ := 0.0
	bestSpec := 0
	for i, offer := range validOffers {
		q, spec := offer.best.q, offer.best.specificity
		if q <= 0 {
			continue
		}
		if bestIdx < 0 || q > bestQ || (q == bestQ && spec > bestSpec) {
			bestIdx = i
			bestQ = q
			bestSpec = spec
		}
	}
	if bestIdx < 0 {
		return "", false
	}
	return validOffers[bestIdx].raw, true
}

// NegotiateVary adds "Accept" to the Vary response header and calls Negotiate.
// Always use NegotiateVary when a route returns different representations for
// the same URL so caches do not mix responses across clients.
func NegotiateVary(w http.ResponseWriter, r *http.Request, offers ...string) (string, bool) {
	AddVary(w, "Accept")
	return Negotiate(r, offers...)
}

// Accepts reports whether the request's Accept header allows mediaType with
// q > 0. Requests without an Accept header accept any valid media type.
func Accepts(r *http.Request, mediaType string) bool {
	_, ok := Negotiate(r, mediaType)
	return ok
}

type acceptRange struct {
	major       string
	sub         string
	q           float64
	specificity int // 3: exact, 2: type/*, 1: */*
	paramCount  int
}

func acceptRanges(lines []string) iter.Seq[acceptRange] {
	return func(yield func(acceptRange) bool) {
		for _, line := range lines {
			for part := range strings.SplitSeq(line, ",") {
				media, params, _ := strings.Cut(trimOWS(part), ";")
				major, sub, ok := parseBareMediaType(media)
				if !ok || major == "*" && sub != "*" {
					continue
				}
				q, count, ok := parseAcceptParams(params)
				if !ok {
					continue
				}
				spec := 3
				if major == "*" {
					spec = 1
				} else if sub == "*" {
					spec = 2
				}
				if !yield(acceptRange{major, sub, q, spec, count}) {
					return
				}
			}
		}
	}
}

func parseBareMediaType(raw string) (major, sub string, ok bool) {
	s := asciiLower(trimOWS(raw))
	if s == "" {
		return "", "", false
	}
	if semi := strings.IndexByte(s, ';'); semi >= 0 {
		media, _, err := mime.ParseMediaType(s)
		if err != nil {
			return "", "", false
		}
		s = media
	}
	slash := strings.IndexByte(s, '/')
	if slash <= 0 || slash == len(s)-1 || strings.IndexByte(s[slash+1:], '/') >= 0 {
		return "", "", false
	}
	major, sub = s[:slash], s[slash+1:]
	if (major != "*" && !isMediaToken(major)) || (sub != "*" && !isMediaToken(sub)) {
		return "", "", false
	}
	return major, sub, true
}

func isMediaToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) || s[i] == '*' {
			return false
		}
	}
	return true
}

// parseAcceptParams parses RFC 9110 Accept parameters and extracts q-value.
// Parameters before q belong to the media range; extension parameters after q
// are ignored once q is validated.
func parseAcceptParams(raw string) (q float64, mediaParams int, ok bool) {
	q = 1.0
	if trimOWS(raw) == "" {
		return q, 0, true
	}
	sawQ := false
	rest := raw
	for {
		part, after, hasSemi := strings.Cut(rest, ";")
		p := trimOWS(part)
		if p != "" {
			eq := strings.IndexByte(p, '=')
			if eq <= 0 {
				return 0, 0, false
			}
			k := trimOWS(p[:eq])
			v := trimOWS(p[eq+1:])
			if len(k) == 1 && (k[0] == 'q' || k[0] == 'Q') {
				if sawQ {
					return 0, 0, false
				}
				parsed, valid := parseQValue(v)
				if !valid {
					return 0, 0, false
				}
				q = parsed
				sawQ = true
			} else if !sawQ {
				mediaParams++
			}
		}
		if !hasSemi {
			break
		}
		rest = after
	}
	return q, mediaParams, true
}

func parseQValue(s string) (float64, bool) {
	if s == "" || len(s) > 5 {
		return 0, false
	}
	switch s[0] {
	case '0':
		if len(s) == 1 {
			return 0, true
		}
		if s[1] != '.' || len(s) > 5 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		v, err := strconv.ParseFloat(s, 64)
		return v, err == nil
	case '1':
		if len(s) == 1 {
			return 1, true
		}
		if s[1] != '.' || len(s) > 5 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] != '0' {
				return 0, false
			}
		}
		return 1, true
	default:
		return 0, false
	}
}
