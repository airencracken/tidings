// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

var dateNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func TestPageDay(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"2019-03-05":                       "2019-03-05",
		" 2019-03-05\n":                    "2019-03-05",
		"2019-03-05T23:30:00-08:00":        "2019-03-05", // March 6 in UTC
		"2019-03-05T00:30:00+1300":         "2019-03-05", // March 4 in UTC
		"2019-03-05T10:00:00.123456Z":      "2019-03-05",
		"2019-03-05 10:00:00 +0000":        "2019-03-05",
		"2019-03-05T10:00":                 "2019-03-05",
		"1851-09-18":                       "1851-09-18",
		"2024-02-29":                       "2024-02-29",
		"2026-12-29T01:00:00+14:00":        "2026-12-29", // already tomorrow somewhere
		"2026-12-30":                       "",
		"2027-01-01":                       "",
		"9999-12-31":                       "",
		"2023-02-29":                       "",
		"2019-13-05":                       "",
		"2019-03-05T25:00:00Z":             "",
		"2019-03-05 and more":              "",
		"2019-03-05<script>":               "",
		"2019-3-5":                         "",
		"03/05/2019":                       "",
		"March 5, 2019":                    "",
		"1970-01-01T00:00:00Z":             "",
		"0001-01-01T00:00:00Z":             "",
		"1799-12-31":                       "",
		"-2019-03-05":                      "",
		"２０１９-03-05":                       "",
		"":                                 "",
		strings.Repeat("2019-03-05", 9999): "",
	} {
		if got := pageDay(raw, dateNow); got != want {
			t.Errorf("pageDay(%.40q) = %q, want %q", raw, got, want)
		}
	}
}

// Whatever a page or an import says, the answer is empty or a real past day
// that reads the same when parsed again.
func TestPageDayProperty(t *testing.T) {
	t.Parallel()
	check := func(raw string, seconds int64, offset int16) bool {
		stamp := time.Unix(seconds%(300*365*86400), 0).In(time.FixedZone("", int(offset)%(14*60)*60))
		for _, value := range []string{raw, stamp.Format(time.RFC3339), stamp.Format(time.DateOnly)} {
			day := pageDay(value, dateNow)
			if day == "" {
				continue
			}
			parsed, err := time.Parse(time.DateOnly, day)
			if err != nil || parsed.After(dateNow.Add(14*time.Hour)) || pageDay(day, dateNow) != day || !strings.HasPrefix(strings.TrimSpace(value), day) {
				return false
			}
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 3000}); err != nil {
		t.Fatal(err)
	}
}

func FuzzPageDate(f *testing.F) {
	f.Add([]byte(`<meta property="article:published_time" content="2019-03-05">`), "2019-03-05")
	f.Add([]byte(`<time itemprop=datePublished datetime=2019-03-05T10:00Z>`), "")
	f.Add([]byte(`<meta content="2019`), "\x00")
	f.Fuzz(func(t *testing.T, page []byte, declared string) {
		if day := pageDate(page, declared, dateNow); day != "" && pageDay(day, dateNow) != day {
			t.Fatalf("%q", day)
		}
	})
}

func TestPageDateSources(t *testing.T) {
	t.Parallel()
	const at = "https://garden.example.org/pruning"
	ld := func(body string) string { return `<script type="application/ld+json">` + body + `</script>` }
	article := func(address, date string) string {
		return fmt.Sprintf(`{"@type":"NewsArticle","url":%q,"datePublished":%q}`, address, date)
	}
	for name, tc := range map[string]struct{ page, want string }{
		"nothing":            {`<p>Published March 5, 2019</p><time datetime="2019-03-05">March 5</time>`, ""},
		"meta property":      {`<meta property="article:published_time" content="2019-03-05T10:00:00Z">`, "2019-03-05"},
		"meta name":          {`<META NAME="Article:Published_Time" CONTENT="2019-03-05"/>`, "2019-03-05"},
		"modified only":      {`<meta property="article:modified_time" content="2019-03-05">`, ""},
		"structured data":    {ld(article(at, "2019-03-05")), "2019-03-05"},
		"no address":         {ld(`{"@type":"BlogPosting","datePublished":["2019-03-05"]}`), "2019-03-05"},
		"modified data only": {ld(`{"@type":"BlogPosting","dateModified":"2019-03-05"}`), ""},
		"not an article":     {ld(`{"@type":"Event","datePublished":"2019-03-05"}`), ""},
		"number":             {ld(`{"@type":"Article","datePublished":1551744000}`), ""},
		"own among related":  {ld(`[` + article("https://garden.example.org/other", "2001-01-01") + `,` + article(at+"/", "2019-03-05") + `]`), "2019-03-05"},
		"only related":       {ld(`[` + article("https://garden.example.org/a", "2001-01-01") + `,` + article("https://garden.example.org/b", "2002-01-01") + `]`), ""},
		"meta wins":          {ld(article(at, "2001-01-01")) + `<meta property="article:published_time" content="2019-03-05">`, "2019-03-05"},
		"bad meta falls on":  {`<meta property="article:published_time" content="soon">` + ld(article(at, "2019-03-05")), "2019-03-05"},
		"marked meta":        {`<meta itemprop="datePublished" content="2019-03-05">`, "2019-03-05"},
		"marked time":        {`<time itemprop="datePublished" datetime="2019-03-05T09:00+01:00">5 March</time>`, "2019-03-05"},
		"marked twice":       {`<meta itemprop="datePublished" content="2019-03-05"><time itemprop="datePublished" datetime="2019-03-05">x</time>`, "2019-03-05"},
		"marked for several": {`<meta itemprop="datePublished" content="2019-03-05"><meta itemprop="datePublished" content="2001-01-01">`, ""},
		"data over marked":   {`<meta itemprop="datePublished" content="2001-01-01"><meta itemprop="datePublished" content="2002-01-01">` + ld(article(at, "2019-03-05")), "2019-03-05"},
		"future":             {`<meta property="article:published_time" content="2031-01-01">`, ""},
	} {
		if got := pageDate([]byte(tc.page), readDeclaredLength([]byte(tc.page), at).Published, dateNow); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// datedPage is a page published on day, or one with no date.
func datedPage(title, day string) string {
	head := ""
	if day != "" {
		head = `<meta property="article:published_time" content="` + day + `">`
	}
	return strings.Replace(pageFixture(title, "Quincewood"), "<head>", "<head>"+head, 1)
}

func TestSavedPageShowsBothDates(t *testing.T) {
	t.Parallel()
	h, _ := pageHarness(t, func(r *http.Request) (int, http.Header, string) {
		if r.URL.Path == "/new" {
			return http.StatusOK, nil, datedPage("Newer page", "2026-01-02")
		}
		return http.StatusOK, nil, datedPage("Older page", "2009-03-05T23:30:00-08:00")
	})
	first := savePageAs(t, h, 2, "https://garden.example.org/new", "page-saved")
	if _, err := h.store.DB.Exec("UPDATE entries SET published=published-3600 WHERE id=?", first); err != nil {
		t.Fatal(err)
	}
	id := savePageAs(t, h, 2, pageURL, "page-saved")
	e, err := h.store.Entry(t.Context(), 2, id)
	if err != nil || e.PageDate != "2009-03-05" || time.Since(time.Unix(e.Published, 0)) > time.Minute {
		t.Fatalf("%+v %v", e, err)
	}
	// Neither a reader's zone nor the time in the page's date moves the day.
	if w := h.request(2, "POST", "/account/timezone", url.Values{"timezone": {"Pacific/Honolulu"}}); w.Code != http.StatusSeeOther {
		t.Fatal("could not set a time zone:", w.Code, w.Body)
	}
	for path, want := range map[string]string{
		fmt.Sprintf("/story/%d", id): `Published <time datetime="2009-03-05">Mar 5, 2009</time> · Saved `,
		"/?view=saved":               `<span>Published <time datetime="2009-03-05">Mar 5, 2009</time></span><time datetime="`,
	} {
		if body := h.request(2, "GET", path, nil).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s lacks %q", path, want)
		}
	}
	// The shelf stays in the order pages were saved.
	if saved := entries(t, h.store, 2, "saved"); len(saved) != 2 || saved[0].ID != id || saved[0].PageDate != "2009-03-05" || saved[1].PageDate != "2026-01-02" {
		t.Fatalf("%+v", saved)
	}
}

func TestSavedPageWithoutADateSaysNothing(t *testing.T) {
	t.Parallel()
	for _, day := range []string{"", "2099-01-01", `2009-03-05 &quot;&gt;&lt;script&gt;`} {
		h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) { return http.StatusOK, nil, datedPage("Pruning", day) })
		id := savePageAs(t, h, 2, pageURL, "page-saved")
		for _, path := range []string{fmt.Sprintf("/story/%d", id), "/?view=saved"} {
			if body := h.request(2, "GET", path, nil).Body.String(); strings.Contains(body, "Published <time") {
				t.Errorf("%q: %s shows a date", day, path)
			}
		}
	}
}

// Get full story fills the date in later, and a fetch without one keeps it.
func TestGetFullStoryFillsInTheDate(t *testing.T) {
	t.Parallel()
	status, day := http.StatusForbidden, ""
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) { return status, nil, datedPage("Pruning", day) })
	id := savePageAs(t, h, 2, pageURL, "page-refused")
	status = http.StatusOK
	for _, step := range []struct{ day, want string }{{"2009-03-05", "2009-03-05"}, {"", "2009-03-05"}, {"2009-03-06", "2009-03-06"}} {
		day = step.day
		if w := h.request(2, "POST", fmt.Sprintf("/story/%d/fetch", id), url.Values{}); w.Code != http.StatusSeeOther {
			t.Fatal(w.Code, w.Body)
		}
		if e, err := h.store.Entry(t.Context(), 2, id); err != nil || e.PageDate != step.want {
			t.Fatalf("after %q: %q %v", step.day, e.PageDate, err)
		}
	}
}

// A page with a date but no story text keeps the date beside its link.
func TestLinkOnlyPageKeepsItsDate(t *testing.T) {
	t.Parallel()
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) {
		return http.StatusOK, nil, `<html><head><title>Bare</title><meta property="article:published_time" content="2009-03-05"></head><body></body></html>`
	})
	id := savePageAs(t, h, 2, pageURL, "page-empty")
	if e, err := h.store.Entry(t.Context(), 2, id); err != nil || e.Body != "" || e.PageDate != "2009-03-05" {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestSharedPageShowsOnlyThePublishedDate(t *testing.T) {
	t.Parallel()
	f := newShareFixture(t)
	page := func(id int64) string {
		_, token := storeLink(t, f.h.store, 2, id, time.Now(), time.Now().Add(time.Hour))
		return visit(f.h, http.MethodGet, token).Body.String()
	}
	for day, want := range map[string]string{"2009-03-05": "Mar 5, 2009", "": ""} {
		id, err := f.h.store.addPage(t.Context(), 2, "https://garden.example.org/p"+day, "", fetchedArticle{Text: "Words", HTML: "<p>Words</p>", Title: "Pruning", Date: day}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		body := page(id)
		if !strings.Contains(body, "Pruning") || strings.Contains(body, `class="comfy-share-date"`) != (want != "") || !strings.Contains(body, want) ||
			strings.Contains(body, time.Now().UTC().Format("Jan 2, 2006")+"</time></p>") {
			t.Errorf("%q: the shared page has the wrong date", day)
		}
	}
}

func TestPageDateSurvivesExportAndIsChecked(t *testing.T) {
	t.Parallel()
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) {
		return http.StatusOK, nil, datedPage("Pruning", "2009-03-05")
	})
	savePageAs(t, h, 2, pageURL, "page-saved")
	raw := h.request(2, "GET", "/account/export", nil).Body.String()
	if strings.Count(raw, "2009-03-05") != 1 {
		t.Fatal("the export lacks the page's date")
	}
	for sent, want := range map[string]string{"2009-03-05": "2009-03-05", "2099-01-01": "", "yesterday": "", "2009-03-05T10:00:00Z": "2009-03-05"} {
		data, err := DecodeExport([]byte(strings.Replace(raw, "2009-03-05", sent, 1)))
		if err != nil {
			t.Fatal(err)
		}
		s := testStore(t)
		if err := s.RestorePersonal(t.Context(), User{ID: 3}, data); err != nil {
			t.Fatal(err)
		}
		if saved := entries(t, s, 3, "saved"); len(saved) != 1 || saved[0].PageDate != want {
			t.Errorf("%q restored as %+v", sent, saved)
		}
	}
	if _, err := h.store.DB.Exec("UPDATE entries SET page_date='March'"); err == nil {
		t.Error("the database took a date of another shape")
	}
}
