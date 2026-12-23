package notify

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ntfyNotifier posts to an ntfy topic.
type ntfyNotifier struct {
	url string
	hc  *http.Client
}

// NewNtfy builds a notifier for an ntfy topic URL, e.g.
// https://ntfy.sh/kishizu or http://host:8085/kishizu.
func NewNtfy(url string) Notifier {
	return &ntfyNotifier{url: url, hc: &http.Client{Timeout: 10 * time.Second}}
}

func (n *ntfyNotifier) Name() string { return "ntfy" }

// ntfyLevels maps kishizu's priorities onto ntfy's 1-5 scale.
//
// ntfy has five levels and kishizu has three, so the mapping is not one to
// one. Low maps to 2 rather than 1 because 1 ("min") does not produce a
// notification on some clients at all, which would make a routine ping
// silently invisible.
var ntfyLevels = map[Priority]int{
	PriorityLow:     2,
	PriorityDefault: 3,
	PriorityHigh:    4,
}

func (n *ntfyNotifier) Send(title, message string, priority Priority) error {
	return n.SendMessage(Message{Title: title, Body: message, Priority: priority})
}

// ntfyAction is ntfy's "http" action button. Clear dismisses the notification
// only once the request has succeeded, so one that stays on screen is how a
// failure shows.
type ntfyAction struct {
	Action  string            `json:"action"`
	Label   string            `json:"label"`
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	Clear   bool              `json:"clear"`
}

func (n *ntfyNotifier) SendMessage(m Message) error {
	req, err := http.NewRequest(http.MethodPost, n.url, strings.NewReader(m.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", m.Title)
	req.Header.Set("Priority", fmt.Sprint(ntfyLevels[m.Priority]))
	if m.Link != "" {
		req.Header.Set("Click", m.Link)
	}
	if m.Button != nil {
		// JSON rather than ntfy's comma-separated form, which would need its
		// own quoting for a body full of commas and quotes.
		actions, err := json.Marshal([]ntfyAction{{
			Action:  "http",
			Label:   m.Button.Label,
			URL:     m.Button.URL,
			Method:  http.MethodPost,
			Headers: map[string]string{"Content-Type": "application/json"},
			Body:    m.Button.JSON,
			Clear:   true,
		}})
		if err != nil {
			return err
		}
		req.Header.Set("Actions", string(actions))
	}
	resp, err := n.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("ntfy %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}
