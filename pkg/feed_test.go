package gohumble

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// pageHTML wraps flight-payload chunks the way humblebundle.com (Next.js)
// embeds them in a page.
func pageHTML(t *testing.T, chunks ...string) []byte {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><html><head><script id="_R_">self.__next_f=self.__next_f||[]</script></head><body>`)
	sb.WriteString(`<script>self.__next_f.push([0])</script>`)
	for _, c := range chunks {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, `<script>self.__next_f.push([1,%s])</script>`, b)
	}
	sb.WriteString(`</body></html>`)
	return []byte(sb.String())
}

func hit(url, title, category string) string {
	return fmt.Sprintf(`{"relationTo":"algolia-hit","value":{"id":"x","url":%q,"title":%q,"category":%q,"endDate":"2026-12-15T19:00:00.000Z","includedItemTitles":["Book One","Book <Two>"]}}`,
		url, title, category)
}

var listingPayload = `1:"$Sreact.fragment"
4f:["$","$L7e","abc",{"feedItems":[` +
	hit("/books/cool-bundle", "Cool Bundle", "books") + `,` +
	hit("/books/older-bundle", "Older Bundle", "books") + `,` +
	hit("/games/wrong-category", "Wrong Category", "games") + `]}]
50:["$","$L7e","def",{"feedItems":[` +
	hit("/books/cool-bundle", "Cool Bundle Duplicate", "books") + `,` +
	`{"relationTo":"pages","value":{"url":"/membership"}}]}]
`

func TestParseListing(t *testing.T) {
	// Split the payload across two push calls, as Next.js does.
	half := len(listingPayload) / 2
	payload, err := flightPayloadFromHTML(pageHTML(t, listingPayload[:half], listingPayload[half:]))
	if err != nil {
		t.Fatalf("flightPayloadFromHTML: %v", err)
	}
	products, err := parseListing(payload, "books")
	if err != nil {
		t.Fatalf("parseListing: %v", err)
	}
	// Duplicate URL and other-category tile are dropped.
	if len(products) != 2 {
		t.Fatalf("got %d products, want 2: %+v", len(products), products)
	}
	if products[0].Title != "Cool Bundle" || products[0].URL != "/books/cool-bundle" {
		t.Errorf("got first product %+v", products[0])
	}
	if len(products[0].IncludedItemTitles) != 2 {
		t.Errorf("got included titles %v", products[0].IncludedItemTitles)
	}
}

func TestParseListingNoBundles(t *testing.T) {
	if _, err := parseListing(listingPayload, "software"); err == nil {
		t.Fatal("expected error for category without bundles")
	}
}

func TestFlightPayloadMissing(t *testing.T) {
	if _, err := flightPayloadFromHTML([]byte("<html><body>nothing here</body></html>")); err == nil {
		t.Fatal("expected error for page without flight data")
	}
}

func TestParseBundlePage(t *testing.T) {
	// The details text row contains multi-byte characters: its length
	// prefix counts bytes, not runes.
	details := "<p>Mortal Realms — überall</p>\n<p>Second paragraph</p>"
	payload := fmt.Sprintf("88:I[27201,[],\"IconMark\"]\n71:T%x,%s"+
		`e:["$","$L6f",null,{"bundleId":"x","children":["$","$L70",null,{"bundlePage":{"id":"x","title":"Cool Bundle","headline":"Only you can save the realms","description":"$undefined","details":"$71","endDate":"2026-12-19T19:00:00.000Z","startDate":"2026-11-29T19:00:00.000Z"}}]}]`+"\n",
		len(details), details)

	page, err := parseBundlePage(payload)
	if err != nil {
		t.Fatalf("parseBundlePage: %v", err)
	}
	if page.StartDate != "2026-11-29T19:00:00.000Z" {
		t.Errorf("got start date %q", page.StartDate)
	}
	if page.Headline != "Only you can save the realms" {
		t.Errorf("got headline %q", page.Headline)
	}
	if page.Details != details {
		t.Errorf("got details %q, want %q", page.Details, details)
	}
}

func TestParseBundlePageDescriptionFallback(t *testing.T) {
	// "details" points at a row the page does not contain; the text is in
	// "description" instead.
	payload := "71:T9,<p>Hi</p>\n" +
		`e:{"bundlePage":{"headline":"H","description":"$71","details":"$72","startDate":"2026-12-02T19:00:00.000Z"}}`
	page, err := parseBundlePage(payload)
	if err != nil {
		t.Fatalf("parseBundlePage: %v", err)
	}
	if page.Details != "<p>Hi</p>" {
		t.Errorf("got details %q, want description text", page.Details)
	}
}

func TestParseBundlePageNoStartDate(t *testing.T) {
	if _, err := parseBundlePage(`1:{"bundlePage":{"title":"x"}}`); err == nil {
		t.Fatal("expected error when no bundle start date is present")
	}
}

func TestResolveString(t *testing.T) {
	cases := map[string]string{
		"plain":      "plain",
		"$undefined": "",
		"$$5 off":    "$5 off",
		"$L7e":       "",
		"$ff":        "", // missing row
	}
	for in, want := range cases {
		if got := resolveString("1:T3,abc", in); got != want {
			t.Errorf("resolveString(%q) = %q, want %q", in, got, want)
		}
	}
	if got := resolveString("1:T3,abc", "$1"); got != "abc" {
		t.Errorf("resolveString($1) = %q, want abc", got)
	}
}

func TestCreateFeed(t *testing.T) {
	products := []Product{
		{URL: "/books/older-bundle", Title: "Older Bundle",
			Details: bundlePage{StartDate: "2026-06-15T18:00:00.000Z", Headline: "Old"}},
		{URL: "/books/cool-bundle", Title: "Cool Bundle",
			Details: bundlePage{StartDate: "2026-07-01T18:00:00.000Z", Headline: "Short blurb", Details: "<p>Detailed</p>"}},
		{URL: "/books/naive-date", Title: "Naive Date",
			IncludedItemTitles: []string{"A & B"},
			Details:            bundlePage{StartDate: "2026-06-01T12:00:00"}},
		{URL: "/books/broken-date", Title: "Broken Date", Details: bundlePage{StartDate: "not-a-date"}},
		{URL: "/books/no-date", Title: "No Date"},
	}

	feed, err := createFeed(products, "books")
	if err != nil {
		t.Fatalf("createFeed: %v", err)
	}

	// Products without a parseable start date are dropped.
	if len(feed.Items) != 3 {
		t.Fatalf("got %d feed items, want 3", len(feed.Items))
	}
	// Newest bundle first.
	first := feed.Items[0]
	if first.Title != "Cool Bundle" || first.Description != "Short blurb" || first.Content != "<p>Detailed</p>" {
		t.Errorf("got first item %+v", first)
	}
	if !feed.Items[0].Created.After(feed.Items[1].Created) {
		t.Error("items are not sorted newest-first")
	}
	// Without marketing text the content falls back to the item list.
	if got := feed.Items[2].Content; got != "<ul><li>A &amp; B</li></ul>" {
		t.Errorf("got fallback content %q", got)
	}
	// Feed timestamp tracks the newest item, not time.Now(), so reruns
	// without new bundles produce byte-identical output.
	want := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	if !feed.Created.Equal(want) {
		t.Errorf("got feed created %v, want %v", feed.Created, want)
	}
	if feed.Title != "Go Humble! RSS Books" {
		t.Errorf("got feed title %q", feed.Title)
	}

	rss, err := feed.ToRss()
	if err != nil {
		t.Fatalf("ToRss: %v", err)
	}
	if !strings.Contains(rss, "https://www.humblebundle.com/books/cool-bundle") {
		t.Error("rss output is missing the product link")
	}
	if !strings.Contains(rss, "+0000") {
		t.Error("rss dates are not in UTC")
	}
}

func TestCreateFeedRefusesEmptyFeed(t *testing.T) {
	products := []Product{{Title: "No Date", URL: "/books/no-date"}}
	if _, err := createFeed(products, "books"); err == nil {
		t.Fatal("expected error when no product yields a valid feed item")
	}
}
