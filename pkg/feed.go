package gohumble

import (
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/gorilla/feeds"
)

var categories = []string{"books", "games", "software"}

var httpClient = &http.Client{Timeout: 30 * time.Second}

// Run updates the RSS feed for every category and writes the .rss files into
// outDir. It returns an error if any category fails, so a scheduled run can
// exit non-zero and surface the failure instead of silently going stale.
func Run(outDir string) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, category := range categories {
		wg.Add(1)
		go func(category string) {
			defer wg.Done()
			if err := updateCategory(category, outDir); err != nil {
				slog.Error("updating category failed", "category", category, "error", err)
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", category, err))
				mu.Unlock()
			} else {
				slog.Info("feed updated", "category", category)
			}
		}(category)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func updateCategory(category, outDir string) error {
	products, err := fetchProducts(category)
	if err != nil {
		return err
	}

	feed, err := createFeed(products, category)
	if err != nil {
		return err
	}

	return writeFeedToFile(feed, filepath.Join(outDir, category+".rss"))
}

// detailFetches limits concurrent bundle-page requests across all categories.
var detailFetches = make(chan struct{}, 4)

// fetchFlightPayload downloads a humblebundle.com page and returns its
// Next.js flight payload.
func fetchFlightPayload(url string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "gohumble-rss/1.0 (+https://github.com/Feuerlord2/Humble-RSS-Site)")

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %d for %s", resp.StatusCode, url)
	}

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return "", err
	}
	return extractFlightPayload(doc)
}

func fetchProducts(category string) ([]Product, error) {
	payload, err := fetchFlightPayload("https://www.humblebundle.com/" + category)
	if err != nil {
		return nil, err
	}
	products, err := parseListing(payload, category)
	if err != nil {
		return nil, err
	}

	// The category page has no start dates or marketing text any more, so
	// each bundle's own page is fetched for them. A bundle whose page fails
	// is left without a start date and skipped by createFeed.
	var wg sync.WaitGroup
	for i := range products {
		wg.Add(1)
		go func(p *Product) {
			defer wg.Done()
			detailFetches <- struct{}{}
			defer func() { <-detailFetches }()

			payload, err := fetchFlightPayload("https://www.humblebundle.com" + p.URL)
			if err == nil {
				p.Details, err = parseBundlePage(payload)
			}
			if err != nil {
				slog.Warn("fetching bundle details failed", "bundle", p.URL, "error", err)
			}
		}(&products[i])
	}
	wg.Wait()
	return products, nil
}

func createFeed(products []Product, category string) (*feeds.Feed, error) {
	feed := &feeds.Feed{
		Title:       fmt.Sprintf("Go Humble! RSS %s", strings.ToUpper(category[:1])+category[1:]),
		Link:        &feeds.Link{Href: "https://feuerlord2.github.io/Humble-RSS-Site/"},
		Description: fmt.Sprintf("Awesome RSS Feeds about HumbleBundle %s bundles!", category),
		Author:      &feeds.Author{Name: "Daniel Winter", Email: "DanielWinterEmsdetten+rss@gmail.com"},
	}

	for _, product := range products {
		if product.Details.StartDate == "" {
			slog.Warn("skipping product without start date", "product", product.Title)
			continue
		}

		// Humble Bundle now emits RFC3339 timestamps with milliseconds
		// ("2026-11-29T19:00:00.000Z"); also accept the naive UTC form the
		// old site used.
		dt, err := time.Parse(time.RFC3339, product.Details.StartDate)
		if err != nil {
			dt, err = time.Parse("2006-01-02T15:04:05", product.Details.StartDate)
		}
		if err != nil {
			slog.Warn("skipping product with invalid date format",
				"product", product.Title, "date", product.Details.StartDate)
			continue
		}

		link := "https://www.humblebundle.com" + product.URL
		feed.Items = append(feed.Items, &feeds.Item{
			Title:       product.Title,
			Link:        &feeds.Link{Href: link},
			Id:          link,
			Content:     itemContent(product),
			Created:     dt.UTC(),
			Description: product.Details.Headline,
		})
	}

	// Never publish an empty feed: an upstream markup change should fail the
	// run loudly rather than wipe the existing feed file.
	if len(feed.Items) == 0 {
		return nil, fmt.Errorf("no valid products for %s", category)
	}

	// Sort items so that latest bundles are on the top.
	sort.Slice(feed.Items, func(i, j int) bool { return feed.Items[i].Created.After(feed.Items[j].Created) })

	// Stamp the feed with the newest item date instead of time.Now() so the
	// output file only changes when the bundles actually change.
	feed.Created = feed.Items[0].Created

	return feed, nil
}

// itemContent is the bundle's marketing text, or a list of its items when
// the bundle page has none.
func itemContent(p Product) string {
	if p.Details.Details != "" {
		return p.Details.Details
	}
	if len(p.IncludedItemTitles) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<ul>")
	for _, t := range p.IncludedItemTitles {
		sb.WriteString("<li>" + html.EscapeString(t) + "</li>")
	}
	sb.WriteString("</ul>")
	return sb.String()
}

func writeFeedToFile(feed *feeds.Feed, path string) error {
	rss, err := feed.ToRss()
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(rss+"\n"), 0o644)
}
