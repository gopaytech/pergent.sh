package toolcall

import (
	"fmt"
	"net/http"
)

// The texts of the errors that have no HTTP status.
const (
	noAnswer = "the model did not answer"
	unread   = "the model's answer could not be read"
	tooLarge = "the model's answer was too large"
	cutOff   = "the model's answer was cut off"
	blocked  = "the provider blocked the model's answer"
)

// Error is every error of Next. Text is one of a few fixed texts: it holds
// nothing of what the provider said, no address and no key.
type Error struct {
	Text string
	// Public is true only when the request reached a public address. The exact
	// text for any other address tells what runs inside the network.
	Public bool
}

func (e *Error) Error() string { return e.Text }

// statusText is the text for an answer whose HTTP status is not a 2xx.
func statusText(status int) string {
	text := "the model answered with an error"
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		text = "the model refused the key"
	case http.StatusNotFound:
		text = "the provider does not know this model or address"
	case http.StatusTooManyRequests:
		text = "the model is over its rate limit or quota"
	}
	return fmt.Sprintf("%s (HTTP %d)", text, status)
}
