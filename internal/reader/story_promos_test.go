package reader

import (
	"fmt"
	"strings"
	"testing"
)

func storyWithEnding(ending string) string {
	var b strings.Builder
	for i := range 8 {
		fmt.Fprintf(&b, "<p>Story paragraph %d tells the reader something real about the harbor ferry and its long history.</p>", i)
	}
	return b.String() + ending
}

// Self-promotion and site leftovers after a story's text are chrome, as
// subscription pitches are.
func TestTrailingPromosAreDropped(t *testing.T) {
	t.Parallel()
	for label, ending := range map[string]string{
		"book plug":       "<p>If you liked the article, you’ll enjoy The Secret Life of Circuits. It features 290+ color diagrams.</p>",
		"video plug":      "<p>Did you know I also make videos? Check them out on YouTube!</p>",
		"script stub":     "<p>(JavaScript is required to see this. Or maybe my stuff broke)</p><p>Here’s another article just for you:</p>",
		"patreon":         "<p>You can support me on Patreon if this helped.</p>",
		"japanese offer":  "<p>宅配紙面の購読者なら、ダブルコース半年割がお得！詳しくはこちら</p>",
		"author box":      "<h2>About the author</h2><p>Joseph Cox</p>",
		"japanese author": "<p>この記事を書いた人</p><p>臼井昭仁</p>",
		"german author":   "<h3>Über den Autor:</h3><p>Max Muster</p>",
	} {
		got, ok := dropSubscriptionPitch(storyWithEnding(ending), "https://example.org/story")
		text := readerText(got, maxStoryText)
		if !ok || !strings.Contains(text, "Story paragraph 7") {
			t.Fatalf("%s: not dropped or story lost (%v): %s", label, ok, text)
		}
		for _, leftover := range []string{"Secret Life", "make videos", "JavaScript", "another article", "Patreon", "購読者", "About the author", "Joseph Cox", "この記事", "臼井", "Autor", "Muster"} {
			if strings.Contains(text, leftover) {
				t.Fatalf("%s: %q left in: %s", label, leftover, text)
			}
		}
	}
}

func TestPromoPhrasesKeepStoryText(t *testing.T) {
	t.Parallel()
	// Early in a story, the same words are the story.
	early := "<p>If you liked the article about the ferry, the commission says, you will like the new timetable even more.</p>" + storyWithEnding("")
	if got, _ := dropSubscriptionPitch(early, "https://example.org/story"); !strings.Contains(got, "If you liked the article") {
		t.Fatal("a phrase early in the story was dropped")
	}
	// A long paragraph is story, whatever it mentions.
	long := storyWithEnding("<p>" + strings.Repeat("The band said fans could support me on Patreon only in jest, and the long interview went on to cover the tour, the album and the label in detail. ", 5) + "</p>")
	if got, _ := dropSubscriptionPitch(long, "https://example.org/story"); !strings.Contains(got, "the long interview") {
		t.Fatal("a long paragraph was dropped for a phrase")
	}
	// An author box label keeps a long line after it, and pictures.
	box := storyWithEnding("<p>About the author</p><p>" + strings.Repeat("A long closing paragraph that is the story's real ending. ", 3) + "</p>")
	if got, _ := dropSubscriptionPitch(box, "https://example.org/story"); !strings.Contains(got, "real ending") {
		t.Fatal("a long line after an author label was dropped")
	}
	pictured := storyWithEnding(`<p>About the author</p><p><img src="https://example.org/a.png" alt="Author"></p>`)
	if got, _ := dropSubscriptionPitch(pictured, "https://example.org/story"); !strings.Contains(got, "<img") {
		t.Fatal("a picture after an author label was dropped")
	}
	// Removed phrases: creators' stories mention these.
	for _, text := range []string{"Fans can become a patron of the studio.", "Readers asked to buy me a coffee instead."} {
		if hasPitchPhrase(text) {
			t.Fatalf("%q counted as a pitch", text)
		}
	}
}
