package weblookup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const maxResults = 3
const maxDocument = 512 << 10

const braveSearchURL = "https://api.search.brave.com/res/v1/web/search"

type Client struct {
	search *http.Client
	fetch  *http.Client
	apiKey string
}

type Page struct {
	URL, Title, Excerpt string
	FetchedAt           time.Time
}

func NewClient(apiKey string) *Client {
	if strings.TrimSpace(apiKey) == "" {
		return nil
	}
	return &Client{
		apiKey: apiKey,
		search: &http.Client{Transport: publicTransport(), Timeout: 3 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		fetch: &http.Client{Transport: publicTransport(), Timeout: 2 * time.Second, CheckRedirect: checkRedirect},
	}
}

func Query(question string) string {
	question = strings.Join(strings.Fields(question), " ")
	words := strings.SplitN(question, " ", 76)
	if len(words) > 75 {
		question = strings.Join(words[:75], " ")
	}
	return truncate(question, 600)
}

// Lookup performs one search and fetches a bounded number of matching public pages.
func (c *Client) Lookup(ctx context.Context, query string, authorize func(context.Context) error) ([]Page, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := authorize(ctx); err != nil {
		return nil, "", err
	}
	results, err := c.searchURLs(ctx, query)
	if err != nil {
		return nil, "failed", nil
	}
	if len(results) == 0 {
		return nil, "no_results", nil
	}
	pages := make([]Page, 0, len(results))
	seen := make(map[string]bool)
	failed := false
	for _, candidate := range results {
		if err := ctx.Err(); err != nil {
			failed = true
			break
		}
		if err := authorize(ctx); err != nil {
			return nil, "", err
		}
		page, err := c.readPage(ctx, candidate.URL, query)
		if err != nil {
			failed = true
			continue
		}
		if !seen[page.URL] {
			pages = append(pages, page)
			seen[page.URL] = true
		}
	}
	switch {
	case len(pages) == 0:
		return nil, "failed", nil
	case failed:
		return pages, "partial", nil
	default:
		return pages, "completed", nil
	}
}

type searchResult struct{ URL string }

func (c *Client) searchURLs(ctx context.Context, query string) ([]searchResult, error) {
	params := url.Values{
		"q": {query}, "count": {"3"}, "country": {"ALL"}, "result_filter": {"web"},
		"spellcheck": {"false"}, "operators": {"false"}, "text_decorations": {"false"},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, braveSearchURL+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Subscription-Token", c.apiKey)
	response, err := c.search.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("web search failed")
	}
	body, err := readBounded(response.Body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Web struct{ Results []searchResult }
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	return payload.Web.Results[:min(maxResults, len(payload.Web.Results))], nil
}

func (c *Client) readPage(ctx context.Context, address, query string) (Page, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !validTarget(request.URL) {
		return Page{}, errUnsafeTarget
	}
	request.URL.Fragment = ""
	request.Header.Set("Accept", "text/html, application/xhtml+xml, text/plain")
	response, err := c.fetch.Do(request)
	if err != nil {
		return Page{}, err
	}
	defer response.Body.Close()
	contentType := response.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if response.StatusCode != http.StatusOK || (mediaType != "text/html" && mediaType != "application/xhtml+xml" && mediaType != "text/plain") {
		return Page{}, errors.New("web page did not return readable text")
	}
	body, err := readBounded(response.Body)
	if err != nil {
		return Page{}, err
	}
	title, excerpt, err := extractPage(body, contentType, mediaType, query)
	if err != nil || excerpt == "" {
		return Page{}, errors.New("web page did not contain a readable excerpt")
	}
	address = response.Request.URL.String()
	if len(address) > 2048 {
		return Page{}, errUnsafeTarget
	}
	if title == "" {
		title = response.Request.URL.Hostname()
	}
	return Page{URL: address, Title: truncate(title, 512), Excerpt: excerpt, FetchedAt: time.Now().UTC().Truncate(time.Microsecond)}, nil
}

func readBounded(reader io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, maxDocument+1))
	if len(body) > maxDocument {
		return nil, errors.New("web response exceeded size limit")
	}
	return body, err
}

func extractPage(body []byte, contentType, mediaType, query string) (string, string, error) {
	encoding, _, _ := charset.DetermineEncoding(body, contentType)
	if mediaType == "text/plain" && !strings.Contains(strings.ToLower(contentType), "charset=") {
		contentType += "; charset=utf-8"
		encoding, _, _ = charset.DetermineEncoding(body, contentType)
	}
	decoded, err := encoding.NewDecoder().Bytes(body)
	if err != nil {
		return "", "", err
	}
	if mediaType == "text/plain" {
		return "", bestExcerpt(strings.Split(string(decoded), "\n"), query), nil
	}
	doc, err := html.Parse(strings.NewReader(string(decoded)))
	if err != nil {
		return "", "", err
	}
	var title string
	var paragraphs []string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		switch node.Data {
		case "script", "style", "template", "noscript", "svg", "nav", "footer", "aside":
			return
		case "title":
			title = textContent(node)
			return
		case "p", "li", "blockquote", "pre":
			paragraphs = append(paragraphs, textContent(node))
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	return title, bestExcerpt(paragraphs, query), nil
}

func textContent(node *html.Node) string {
	var out strings.Builder
	var walk func(*html.Node)
	walk = func(child *html.Node) {
		if child.Type == html.TextNode {
			out.WriteString(child.Data)
		} else if child.Data != "script" && child.Data != "style" && child.Data != "template" && child.Data != "noscript" {
			for next := child.FirstChild; next != nil; next = next.NextSibling {
				walk(next)
			}
		}
	}
	walk(node)
	return strings.Join(strings.Fields(out.String()), " ")
}

func bestExcerpt(paragraphs []string, query string) string {
	terms := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	var best string
	bestScore := -1
	for _, paragraph := range paragraphs {
		paragraph = strings.Join(strings.Fields(paragraph), " ")
		if len([]rune(paragraph)) < 12 {
			continue
		}
		folded := strings.ToLower(paragraph)
		score := 0
		for _, term := range terms {
			if len([]rune(term)) > 1 && strings.Contains(folded, term) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = paragraph, score
		}
	}
	return truncate(best, 800)
}

func truncate(value string, limit int) string {
	characters := []rune(value)
	return string(characters[:min(len(characters), limit)])
}
