package weblookup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestLookupFetchesActualExcerptsAndBoundsResults(t *testing.T) {
	var searches, fetches, checks int
	client := NewClient("fixture-key")
	client.search.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		searches++
		if request.Header.Get("X-Subscription-Token") != "fixture-key" || request.URL.Query().Get("q") != "solar panels" {
			t.Fatalf("unexpected search input: %s", request.URL)
		}
		return fixtureHTTP(200, "application/json", `{"web":{"results":[
			{"url":"https://example.com/panels","description":"search result snippet"},
			{"url":"https://example.org/block"},{"url":"file:///page.txt"},
			{"url":"https://example.net/outside-budget"}
		]}}`), nil
	})
	client.fetch.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		fetches++
		if request.Header.Get("X-Subscription-Token") != "" {
			t.Error("provider credential reached a result page")
		}
		if request.URL.Path == "/block" {
			response := fixtureHTTP(302, "text/plain", "")
			response.Header.Set("Location", "http://127.0.0.1/")
			return response, nil
		}
		if request.URL.Path != "/panels" {
			t.Fatalf("unexpected fetch: %s", request.URL)
		}
		response := fixtureHTTP(200, "text/html; charset=utf-8",
			"<title>Fixture source</title><nav><p>solar panels navigation</p></nav><p>General introduction.</p>"+
				"<p>Solar panels convert light into electricity.<script>untrusted markup</script></p>")
		response.Request = request
		return response, nil
	})
	pages, status, err := client.Lookup(t.Context(), "solar panels", func(context.Context) error {
		checks++
		return nil
	})
	if err != nil || status != "partial" || len(pages) != 1 || searches != 1 || fetches != 2 || checks != 4 {
		t.Fatalf("pages=%+v, status=%s, error=%v, searches=%d fetches=%d checks=%d", pages, status, err, searches, fetches, checks)
	}
	page := pages[0]
	if page.URL != "https://example.com/panels" || page.Title != "Fixture source" ||
		page.Excerpt != "Solar panels convert light into electricity." || page.FetchedAt.IsZero() {
		t.Fatalf("unexpected saved excerpt %+v", page)
	}
	denied := errors.New("execution ended")
	if _, _, err := client.Lookup(t.Context(), "solar panels", func(context.Context) error { return denied }); !errors.Is(err, denied) || searches != 1 {
		t.Fatalf("unauthorized search reached the provider: %v, searches=%d", err, searches)
	}
}

func TestTargetsAreRestrictedToPublicHTTP(t *testing.T) {
	for _, endpoint := range []string{
		"file:///sample.txt", "https://localhost/", "http://127.0.0.1/", "http://10.0.0.1/",
		"http://169.254.169.254/", "https://[fc00::1]/", "http://[::ffff:127.0.0.1]/",
		"https://example.com:8080/", "https://user@example.com/", "http://100.64.0.1/",
	} {
		target, err := url.Parse(endpoint)
		if err != nil || validTarget(target) {
			t.Errorf("expected target rejection: %s", endpoint)
		}
	}
	if target, _ := url.Parse("https://example.com/"); !validTarget(target) {
		t.Error("public HTTPS domain rejected")
	}
	if got, want := Query("  "+strings.Repeat("字幕", 400)), strings.Repeat("字幕", 300); got != want {
		t.Fatalf("query did not honor the character budget: %d", len([]rune(got)))
	}
}

func fixtureHTTP(status int, contentType, contents string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(contents))}
}
