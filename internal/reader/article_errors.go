package reader

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

var (
	errArticleType     = errors.New("publisher did not return an article page")
	errArticleTooLarge = errors.New("article exceeds the size limit")
	errArticleEmpty    = errors.New("no readable story found")
	errArticleParse    = errors.New("article could not be extracted")
	errArticleBlocked  = errors.New("publisher returned an access-denied page")
	// errArticleComplex is Tidings' own element limit, not the publisher's
	// doing, so it records no outcome for the source.
	errArticleComplex = errors.New("article page has more elements than Tidings parses")
)

const articleBlockedNotice = "The publisher blocked full-story fetching. Read the feed excerpt below or open the original on the publisher’s site."

// Require the shape of a denial page so stories discussing access errors
// still go through extraction normally.
func isArticleDenial(text string) bool {
	text = strings.ToLower(strings.Join(strings.Fields(text[:min(len(text), 2048)]), " "))
	text = strings.TrimPrefix(strings.TrimPrefix(text, "access denied "), "access denied ")
	return (strings.HasPrefix(text, "you don't have permission to access ") ||
		strings.HasPrefix(text, "you don't have permissions to access ")) &&
		(strings.Contains(text, "reference #") || strings.Contains(text, "errors.edgesuite.net/"))
}

// Return only controlled text and structured log fields. Raw network errors may
// contain article URLs, signed query values, or publisher-supplied text.
func articleFailure(err error) (message, reason string, status int) {
	var publisher *publisherError
	if errors.As(err, &publisher) {
		status = publisher.Status
		reason = "publisher-status"
		switch status {
		case http.StatusUnauthorized:
			return "The publisher requires sign-in for this article (HTTP 401).", reason, status
		case http.StatusForbidden:
			return "The publisher refused this fetch (HTTP 403). Read the feed excerpt below or open the original on the publisher’s site.", reason, status
		case http.StatusNotFound:
			return "The publisher could not find this article (HTTP 404).", reason, status
		case http.StatusTooManyRequests:
			return "The publisher is limiting requests (HTTP 429). Try again later.", reason, status
		default:
			return fmt.Sprintf("The publisher returned HTTP %d. Try again later.", status), reason, status
		}
	}
	var network net.Error
	switch {
	case errors.Is(err, errArticleBlocked):
		return articleBlockedNotice, "publisher-blocked", 0
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		return "The publisher took too long to respond. Try again later.", "timeout", 0
	case errors.Is(err, errArticleType):
		return "The publisher returned a file instead of an article page.", "content-type", 0
	case errors.Is(err, errArticleTooLarge):
		return "This article is too large to fetch here.", "size-limit", 0
	case errors.Is(err, errArticleComplex):
		return "This page is too complex for Tidings to find the story in. Open the original on the publisher’s site.", "element-limit", 0
	case errors.Is(err, errArticleEmpty), errors.Is(err, errArticleParse):
		return "Could not find the story text on this page.", "extraction", 0
	default:
		return "Could not connect to the publisher. Try again later.", "connection", 0
	}
}
