package gohumble

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// humblebundle.com is a Next.js app. Its pages no longer embed a plain JSON
// blob; the data is shipped as a React Server Components "flight" payload in
// inline <script>self.__next_f.push([1,"..."])</script> tags. The payload is
// a sequence of rows ("<id>:<json>" or "<id>:T<hexlen>,<text>") in which the
// product objects appear as ordinary JSON, so they can be located by a
// marker and decoded in place.

const flightPushPrefix = "self.__next_f.push("

// extractFlightPayload concatenates the string chunks of every
// self.__next_f.push([1, "..."]) call in the HTML document.
func extractFlightPayload(doc *goquery.Document) (string, error) {
	var sb strings.Builder
	doc.Find("script").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if !strings.HasPrefix(text, flightPushPrefix) {
			return
		}
		text = strings.TrimSuffix(strings.TrimSuffix(text, ";"), ")")
		text = text[len(flightPushPrefix):]

		var args []json.RawMessage
		if err := json.Unmarshal([]byte(text), &args); err != nil || len(args) < 2 {
			return
		}
		var kind int
		if err := json.Unmarshal(args[0], &kind); err != nil || kind != 1 {
			return
		}
		var chunk string
		if err := json.Unmarshal(args[1], &chunk); err != nil {
			return
		}
		sb.WriteString(chunk)
	})
	if sb.Len() == 0 {
		return "", errors.New("no Next.js flight data (self.__next_f) found in page")
	}
	return sb.String(), nil
}

// decodeAll decodes the JSON value that starts at every occurrence of marker
// in payload (offset bytes into the marker) and passes it to fn.
func decodeAll(payload, marker string, offset int, fn func(dec *json.Decoder) error) error {
	for i := 0; ; {
		j := strings.Index(payload[i:], marker)
		if j < 0 {
			return nil
		}
		start := i + j + offset
		if err := fn(json.NewDecoder(strings.NewReader(payload[start:]))); err != nil {
			return err
		}
		i = i + j + len(marker)
	}
}

// resolveString turns a flight-encoded string value into plain text:
// "$undefined" becomes "", "$$..." is an escaped literal "$...", and a
// "$<hex id>" reference is looked up as a text row ("<id>:T<hexlen>,...").
func resolveString(payload, value string) string {
	switch {
	case value == "" || value == "$undefined":
		return ""
	case strings.HasPrefix(value, "$$"):
		return value[1:]
	case strings.HasPrefix(value, "$"):
		id := value[1:]
		if _, err := strconv.ParseUint(id, 16, 64); err != nil {
			return "" // some other special value ($L, $S, ...), not text
		}
		return textRow(payload, id)
	default:
		return value
	}
}

// textRow returns the content of the text row with the given id. Its length
// is given in bytes, as hex, between the "T" and the comma.
func textRow(payload, id string) string {
	header := id + ":T"
	for i := 0; ; {
		j := strings.Index(payload[i:], header)
		if j < 0 {
			return ""
		}
		pos := i + j
		i = pos + len(header)
		if pos != 0 && payload[pos-1] != '\n' {
			continue // matched inside some other row
		}
		comma := strings.IndexByte(payload[i:], ',')
		if comma < 0 {
			return ""
		}
		n, err := strconv.ParseUint(payload[i:i+comma], 16, 64)
		if err != nil {
			continue
		}
		start := i + comma + 1
		end := start + int(n)
		if end > len(payload) {
			end = len(payload)
		}
		return payload[start:end]
	}
}

// parseListing extracts the bundles of one category from the flight payload
// of a category page such as https://www.humblebundle.com/books.
func parseListing(payload, category string) ([]Product, error) {
	const marker = `{"relationTo":"algolia-hit","value":`
	seen := make(map[string]bool)
	var products []Product
	err := decodeAll(payload, marker, 0, func(dec *json.Decoder) error {
		var hit struct {
			Value Product `json:"value"`
		}
		if err := dec.Decode(&hit); err != nil {
			return fmt.Errorf("decoding product tile: %w", err)
		}
		p := hit.Value
		if p.URL == "" || seen[p.URL] {
			return nil
		}
		if p.Category != "" && p.Category != category {
			return nil
		}
		seen[p.URL] = true
		p.Title = resolveString(payload, p.Title)
		products = append(products, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return nil, fmt.Errorf("no %s bundles found in page data", category)
	}
	return products, nil
}

// parseBundlePage extracts the bundle details from the flight payload of a
// bundle page such as https://www.humblebundle.com/books/some-bundle.
func parseBundlePage(payload string) (bundlePage, error) {
	const marker = `"bundlePage":{`
	var (
		page  bundlePage
		found bool
	)
	err := decodeAll(payload, marker, len(marker)-1, func(dec *json.Decoder) error {
		if found {
			return nil
		}
		var raw struct {
			StartDate   string `json:"startDate"`
			Headline    string `json:"headline"`
			Details     string `json:"details"`
			Description string `json:"description"`
		}
		if err := dec.Decode(&raw); err != nil {
			// The marker may also appear in a shape we do not expect
			// (e.g. a reference); keep looking.
			return nil
		}
		if raw.StartDate == "" {
			return nil
		}
		found = true
		// The marketing text lives in "details" on most bundles and in
		// "description" on others; either may be a reference to a text row
		// that the page does not include.
		details := strings.TrimSpace(resolveString(payload, raw.Details))
		if details == "" {
			details = strings.TrimSpace(resolveString(payload, raw.Description))
		}
		page = bundlePage{
			StartDate: resolveString(payload, raw.StartDate),
			Headline:  resolveString(payload, raw.Headline),
			Details:   details,
		}
		return nil
	})
	if err != nil {
		return bundlePage{}, err
	}
	if !found {
		return bundlePage{}, errors.New("no bundle data with a start date found in page")
	}
	return page, nil
}

// flightPayloadFromHTML is a convenience wrapper for tests and callers that
// hold the raw HTML.
func flightPayloadFromHTML(html []byte) (string, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(html))
	if err != nil {
		return "", err
	}
	return extractFlightPayload(doc)
}
