// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build preview

package reader

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/airencracken/comfylib/token"
)

func answersWorld(t *testing.T) (*harness, string) {
	t.Helper()
	h, _ := lookWorld(t)
	file := filepath.Join(t.TempDir(), "answers.json")
	if err := h.app.PreviewAnswers(file); err != nil {
		t.Fatal(err)
	}
	return h, file
}

func readAnswers(t *testing.T, file string) []previewRound {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var got previewAnswers
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got.Rounds
}

func TestAnswersStartWithInterestsAndAreKept(t *testing.T) {
	t.Parallel()
	h, file := answersWorld(t)
	first := h.request(2, "GET", "/answers", nil)
	if first.Code != 200 || !strings.Contains(first.Body.String(), "What are you interested in?") {
		t.Fatal(first.Code)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("made a list with no interests")
	}
	if w := h.request(2, "POST", "/answers/interests", url.Values{"interests": {"space telescopes: astronomy\r\n\r\nbread baking\r\n"}}); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if saved, err := h.store.interestMeanings(t.Context(), 2); err != nil || !slices.Equal(saved, []savedInterest{{"bread baking", ""}, {"space telescopes", "astronomy"}}) {
		t.Fatal(saved, err)
	}
	page := h.request(2, "GET", "/answers", nil).Body.String()
	rounds := readAnswers(t, file)
	if len(rounds) != 1 || len(rounds[0].Stories) == 0 {
		t.Fatal("no list was made")
	}
	picked := map[string]bool{}
	for i, s := range rounds[0].Stories {
		if len(s.Picked) == 0 || s.Reason == "" || !strings.Contains(page, `id="story-`+strconv.Itoa(i)+`"`) {
			t.Errorf("%+v", s)
		}
		for _, by := range s.Picked {
			picked[by] = true
		}
	}
	if !picked["new"] || !picked["old"] {
		t.Error("the list is not a mix", picked)
	}
	// The page must not give away which method chose a story.
	_, cards, _ := strings.Cut(page, `id="story-0"`)
	for _, no := range []string{"picked", "near miss", `"old"`, "follow this source"} {
		if strings.Contains(strings.ToLower(cards), no) {
			t.Errorf("the page says %q", no)
		}
	}
	answer := func(form url.Values) int { return h.request(2, "POST", "/answers", form).Code }
	if code := answer(url.Values{"round": {"0"}, "story": {"0"}, "about": {"yes"}, "want": {"no"}, "note": {"A <b>note</b>"}}); code != 303 {
		t.Fatal(code)
	}
	if code := answer(url.Values{"round": {"0"}, "story": {"0"}, "about": {"partly"}, "want": {"no"}, "note": {"A <b>note</b>"}}); code != 303 {
		t.Fatal(code)
	}
	got := readAnswers(t, file)[0].Stories[0]
	if got.About != "partly" || got.Want != "no" || got.Note != "A <b>note</b>" || got.Title != rounds[0].Stories[0].Title {
		t.Errorf("%+v", got)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Error("others can read the answers", info.Mode())
	}
	if page := h.request(2, "GET", "/answers", nil).Body.String(); strings.Contains(page, "<b>note") || !strings.Contains(page, "1 of ") {
		t.Error("the answer is not shown, or its note is markup")
	}
	// A new list keeps the old one, and a restart keeps both.
	if w := h.request(2, "POST", "/answers/new", nil); w.Code != 303 {
		t.Fatal(w.Code)
	}
	for _, s := range readAnswers(t, file)[1].Stories {
		if s.URL == got.URL {
			t.Error("a judged story is asked about again")
		}
	}
	again := webHarness(t)
	if err := again.app.PreviewAnswers(file); err != nil {
		t.Fatal(err)
	}
	if rounds := readAnswers(t, file); len(rounds) != 2 || rounds[0].Stories[0].Want != "no" {
		t.Error("answers were lost")
	}
}

func TestAnswersRefuseBadInput(t *testing.T) {
	t.Parallel()
	h, file := answersWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	h.request(2, "GET", "/answers", nil)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string][2]string{
		"another round": {"round", "1"}, "negative": {"story", "-1"}, "far": {"story", "9999"}, "words": {"story", "x"},
		"answer": {"about", "maybe"}, "want": {"want", "partly"}, "long note": {"note", strings.Repeat("n", 2001)},
	} {
		form := url.Values{"round": {"0"}, "story": {"0"}, "about": {"yes"}, "want": {"yes"}}
		form.Set(change[0], change[1])
		if w := h.request(2, "POST", "/answers", form); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	for _, path := range []string{"/answers", "/answers/new", "/answers/interests"} {
		if w := h.request(2, "POST", path, url.Values{"csrf": {"wrong"}}); w.Code != 403 {
			t.Errorf("%s: %d", path, w.Code)
		}
		if w := h.request(0, "POST", path, nil); w.Code == 200 || w.Code == 204 {
			t.Errorf("%s without signing in: %d", path, w.Code)
		}
	}
	if w := h.request(2, "POST", "/answers/interests", url.Values{"interests": {"---"}}); w.Code != 400 {
		t.Error(w.Code)
	}
	if after, err := os.ReadFile(file); err != nil || string(after) != string(before) {
		t.Error("a refused answer changed the file", err)
	}
}

func TestAnswersAreWholeOrNotWritten(t *testing.T) {
	t.Parallel()
	h, file := answersWorld(t)
	lookInterests(t, h, 2, "space telescopes")
	h.request(2, "GET", "/answers", nil)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil { // the rename fails
		t.Fatal(err)
	}
	form := url.Values{"round": {"0"}, "story": {"0"}, "about": {"yes"}, "want": {"yes"}, "csrf": {token.SessionCSRF(h.tokens[2], "tidings:forms")}}
	r := httptest.NewRequest("POST", "/answers", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "application/json")
	r.AddCookie(&http.Cookie{Name: h.app.cookieName(), Value: h.tokens[2]})
	w := httptest.NewRecorder()
	h.app.ServeHTTP(w, r)
	if w.Code != 500 {
		t.Error("said it was saved", w.Code)
	}
	left, err := os.ReadDir(filepath.Dir(file))
	if err != nil || len(left) != 1 {
		t.Error("left a half-written file", left, err)
	}
	if page := h.request(2, "GET", "/answers", nil).Body.String(); !strings.Contains(page, "0 of ") {
		t.Error("shows an answer that was not kept")
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(file), "bad.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.app.PreviewAnswers(filepath.Join(filepath.Dir(file), "bad.json")); err == nil {
		t.Error("a damaged file was taken for an empty one")
	}
}
