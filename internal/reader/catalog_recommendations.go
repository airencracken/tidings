package reader

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type catalogInterest struct {
	Weight int
	Reason string
}

type catalogPick struct {
	Source    catalogSource
	Score     int
	Preferred bool
}

func recommendCatalog(catalog []Suggestion, enabled map[string]bool, followed []Feed) []catalogSource {
	publishers := map[string]Suggestion{}
	for _, item := range catalog {
		publishers[item.URL] = item
	}
	followedURLs := map[string]bool{}
	languages := map[string]bool{"English": true}
	interests := map[string]catalogInterest{}
	addInterest := func(topic, reason string, weight int) {
		interest := interests[topic]
		interest.Weight += weight
		if interest.Reason == "" {
			interest.Reason = reason
		}
		interests[topic] = interest
	}
	for _, feed := range followed {
		followedURLs[feed.URL] = true
		item, inCatalog := publishers[feed.URL]
		if inCatalog {
			languages[item.Language] = true
			addInterest(catalogWords(item.Category), "Because you follow "+item.Title, 3)
		}
		for _, tag := range feed.Tags {
			topic := catalogWords(tag)
			if topic != "" && (!inCatalog || topic != catalogWords(item.Category)) {
				addInterest(topic, "Matches your tag "+tag, 2)
			}
		}
	}

	var picks []catalogPick
	for _, item := range catalog {
		if followedURLs[item.URL] || !enabled[item.Category] || !languages[item.Language] || item.Category == localNewsCategory {
			continue
		}
		interest := interests[catalogWords(item.Category)]
		score, reason := interest.Weight*3, interest.Reason
		text := " " + catalogWords(item.Title+" "+item.Description) + " "
		for topic, related := range interests {
			if utf8.RuneCountInString(topic) >= 3 && related.Weight > 0 && strings.Contains(text, " "+topic+" ") &&
				(related.Weight > score || (related.Weight == score && related.Reason < reason)) {
				score, reason = related.Weight, related.Reason
			}
		}
		if score > 0 {
			picks = append(picks, catalogPick{Source: catalogSource{Suggestion: item, Reason: reason}, Score: score})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool { return picks[i].Score > picks[j].Score })
	var result []catalogSource
	counts := map[string]int{}
	for _, pick := range picks {
		if counts[pick.Source.Category] < 2 {
			result = append(result, pick.Source)
			counts[pick.Source.Category]++
		}
		if len(result) == 6 {
			break
		}
	}
	return result
}

func catalogWords(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// Give the languages the reader already follows and English first choice.
// Keep a fallback when a topic only has coverage in a different language.
func catalogPreferences(catalog []Suggestion, followed []Feed) map[string]bool {
	urls := make(map[string]bool, len(followed))
	for _, feed := range followed {
		urls[feed.URL] = true
	}
	langs := map[string]bool{"English": true}
	for _, item := range catalog {
		if urls[item.URL] {
			langs[item.Language] = true
		}
	}
	return langs
}

func matchingSources(catalog []Suggestion, enabled map[string]bool, followed []Feed, interests []readingInterest) []catalogSource {
	preferred := catalogPreferences(catalog, followed)
	alreadyFollowed := make(map[string]bool, len(followed))
	for _, feed := range followed {
		alreadyFollowed[feed.URL] = true
	}
	var picks []catalogPick
	for _, item := range catalog {
		if alreadyFollowed[item.URL] || !enabled[item.Category] || item.Category == localNewsCategory {
			continue
		}
		match, score := bestInterest(interests, item.Title, item.Category+" "+item.Description)
		if score > 0 {
			reason := "Matches “" + match.Phrase + "”"
			if match.Learned {
				reason = "Similar to stories you read about “" + match.Phrase + "”"
			}
			picks = append(picks, catalogPick{Source: catalogSource{
				Suggestion: item, Reason: reason,
			}, Score: score, Preferred: preferred[item.Language]})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool {
		if picks[i].Preferred != picks[j].Preferred {
			return picks[i].Preferred
		}
		return picks[i].Score > picks[j].Score
	})
	result := make([]catalogSource, 0, min(6, len(picks)))
	// Give each matched topic a turn before filling the remaining places.
	seen := map[string]bool{}
	for _, primary := range []bool{true, false} {
		used := map[string]bool{}
		for _, pick := range picks {
			if pick.Preferred != primary || seen[pick.Source.Reason] {
				continue
			}
			seen[pick.Source.Reason] = true
			used[pick.Source.URL] = true
			result = append(result, pick.Source)
			if len(result) == 6 {
				return result
			}
		}
		if primary {
			for _, pick := range picks {
				if pick.Preferred && !used[pick.Source.URL] {
					result = append(result, pick.Source)
					if len(result) == 6 {
						return result
					}
				}
			}
		}
	}
	return result
}
