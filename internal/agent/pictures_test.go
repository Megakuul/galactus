package agent

import (
	"testing"
	"time"
)

func TestPictureLimit(t *testing.T) {
	now := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		text  string
		limit bool
		until time.Time
	}{
		// Seen on 2026-12-25: no quota problem, whatever account asks.
		{"image failed to generate: transport error (Unavailable, HTTP 503): No capacity available for model gemini-nano-banana-3 on the server: UNAVAILABLE (code 503): No capacity available for model gemini-nano-banana-3 on the server", false, time.Time{}},
		{"HTTP 429: No capacity available for model gemini-nano-banana-3 on the server: RESOURCE_EXHAUSTED (code 429)", false, time.Time{}},
		{"Error 429 RESOURCE_EXHAUSTED: The model is overloaded. Please try again later.", false, time.Time{}},
		{"MODEL_CAPACITY_EXHAUSTED: RESOURCE_EXHAUSTED, retryDelay:39s", false, time.Time{}},
		{"Error 429 Status: RESOURCE_EXHAUSTED retryDelay:30s", false, time.Time{}},
		{"No capacity left for you: You have exhausted your quota on this model. Resets in 5d 3h", true, now.Add(123 * time.Hour)},
		{"The picture shows a tank. It was refused by nobody.", false, time.Time{}},
		{"blocked by content safety filters", false, time.Time{}},
		{"I made 1.jpg.", false, time.Time{}},
		// Wordings of the API and the CLI (antigravity.go), none seen for pictures.
		{"You have exhausted your quota on this model. Resets in 5d 3h 59m", true, now.Add(5*24*time.Hour + 3*time.Hour + 59*time.Minute)},
		{"You've reached your quota limit. Resets 2026-12-31T15:26:23Z.", true, at("2026-12-31T15:26:23Z")},
		{"Error 429 Status: RESOURCE_EXHAUSTED retryDelay:7200s", true, now.Add(2 * time.Hour)},
		{"image quota exceeded; your quota will reset after 146h26m23s.", true, now.Add(146*time.Hour + 26*time.Minute + 23*time.Second)},
		{"Error word for word:\n```\nimage generation limit reached, it will fully refresh in 6 days, 2 hours.\n```", true, now.Add(146 * time.Hour)},
		{"The image quota is used up until 31 December.", true, at("2026-12-31T00:00:00Z")},
		{"quota exhausted, try again on January 3", true, at("2027-01-03T00:00:00Z")},
		{"quota exceeded, resets 2026-12-31 15:26 UTC", true, at("2026-12-31T15:26:00Z")},
		{"RESOURCE_EXHAUSTED: quota exceeded", true, time.Time{}},
		{"You have reached your limit for image generation. Resets in 5d 3h", true, now.Add(123 * time.Hour)},
		{"You've hit the daily limit on generating images.", true, time.Time{}},
		{"The prompt is too long: 4000 characters is the limit for images.", false, time.Time{}},
		{"quota exceeded, resets 2031-01-01T00:00:00Z", true, time.Time{}},
	} {
		l := PictureLimit(c.text, now)
		if (l != nil) != c.limit {
			t.Errorf("%q: %+v", c.text, l)
			continue
		}
		if l != nil && (!l.Until.Equal(c.until) || l.Message == "") {
			t.Errorf("%q: until %v (%q), want %v", c.text, l.Until, l.Message, c.until)
		}
	}
}
