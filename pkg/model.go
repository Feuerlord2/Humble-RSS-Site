package gohumble

// Product is one bundle tile from a category page (an "algolia-hit" in the
// page's flight data). Unknown JSON fields are ignored by encoding/json.
type Product struct {
	URL                string   `json:"url"`
	Title              string   `json:"title"`
	Category           string   `json:"category"`
	EndDate            string   `json:"endDate"`
	IncludedItemTitles []string `json:"includedItemTitles"`

	// Filled in from the bundle's own page, since the category page no
	// longer carries a start date or marketing text.
	Details bundlePage `json:"-"`
}

// bundlePage holds the fields the feed needs from a bundle page.
type bundlePage struct {
	StartDate string // e.g. "2026-11-29T19:00:00.000Z"
	Headline  string // short tagline, used as the item description
	Details   string // HTML marketing text, used as the item content
}
