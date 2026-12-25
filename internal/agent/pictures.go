package agent

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A sentence that says a quota is gone. The wording of a refused picture quota was not recorded when
// it was seen, so this takes any sentence that says a quota is gone.
var pictureQuotaRe = regexp.MustCompile(`(?i)\bquota\b[^.\n]{0,80}\b(exceeded|exhausted|reached|used up|depleted)|\b(exceeded|exhausted|reached|used up|hit|depleted)\b[^.\n]{0,80}\b(quota|(image|picture)s? (generation )?limit)|\b(image|picture)s? (generation )?limit\b[^.\n]{0,40}\b(exceeded|reached|exhausted)|\b(reached|hit|exceeded)\b[^.\n]{0,40}\blimits?\b[^.\n]{0,40}\b(image|picture)s?\b`)

// Google short of capacity ("No capacity available for model
// gemini-nano-banana-3 on the server", seen on 2026-12-25) passes by itself and
// says nothing about the account. It comes with the same codes as a used-up
// quota (429, RESOURCE_EXHAUSTED), so next to it only a sentence counts.
var (
	noCapacityRe = regexp.MustCompile(`(?i)\b(no|not enough|insufficient|out of|lack of) (\w+ )?capacity\b|CAPACITY_EXHAUSTED|\bcapacity\b[^.\n]{0,40}\bexhausted|\boverloaded\b|\bhigh (demand|load|traffic)\b`)
	quotaGoneRe  = regexp.MustCompile(`(?i)QUOTA_EXCEEDED|QUOTA_EXHAUSTED|reached your quota limit|exhausted your quota|exceeded your current quota|AI credits balance is too low|prepaid balance is insufficient`)
)

// minPictureReset: what lifts sooner is a limit on the rate of requests, to be
// waited for and no reason to ask for another account.
const minPictureReset = 10 * time.Minute

var (
	resetWordRe  = regexp.MustCompile(`(?i)reset|refresh|retry|try again|available again|renew|lifts?\b|\buntil\b`)
	stampRe      = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	plainStampRe = regexp.MustCompile(`(\d{4}-\d\d-\d\d)(?:[ ,]+(\d\d:\d\d))?`)
	durationRe   = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(days?|d|hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)(?:\b|\d)`)
	monthDayRe   = regexp.MustCompile(`(?i)\b(?:(\d{1,2})\.? (jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*|(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.? (\d{1,2}))\b`)
)

// maxPictureReset bounds what is believed: no plan has a longer period.
const maxPictureReset = 32 * 24 * time.Hour

// PictureLimit reads from the error of an image tool that the account's quota
// for pictures is used up, nil if it says anything else. Until is zero when
// the text names no time.
func PictureLimit(text string, now time.Time) *Limit {
	at := agyLimitRe.FindStringIndex(text)
	if q := pictureQuotaRe.FindStringIndex(text); q != nil && (at == nil || q[0] < at[0]) {
		at = q
	}
	if at == nil {
		return nil
	}
	if noCapacityRe.MatchString(text) && !quotaGoneRe.MatchString(text) && !pictureQuotaRe.MatchString(text) {
		return nil
	}
	line := text[strings.LastIndexByte(text[:at[0]], '\n')+1:]
	l := &Limit{Message: strings.TrimSpace(firstLine(line))}
	if r := []rune(l.Message); len(r) > 500 {
		l.Message = string(r[:500]) + "…"
	}
	if t := pictureReset(text, now); t.After(now) && t.Before(now.Add(maxPictureReset)) {
		if t.Before(now.Add(minPictureReset)) {
			return nil
		}
		l.Until = t
	}
	return l
}

// pictureReset finds the time after the first word that announces one.
func pictureReset(text string, now time.Time) time.Time {
	for _, at := range resetWordRe.FindAllStringIndex(text, -1) {
		rest := text[at[0]:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[:nl]
		}
		if len(rest) > 120 {
			rest = rest[:120]
		}
		if s := stampRe.FindString(rest); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t
			}
		}
		if m := plainStampRe.FindStringSubmatch(rest); m != nil {
			clock := m[2]
			if clock == "" {
				clock = "00:00"
			}
			if t, err := time.Parse("2006-01-02 15:04", m[1]+" "+clock); err == nil {
				return t
			}
		}
		if m := monthDayRe.FindStringSubmatch(rest); m != nil {
			if t, err := time.Parse("2 Jan 2006", m[1]+m[4]+" "+m[2]+m[3]+" "+strconv.Itoa(now.UTC().Year())); err == nil {
				if t.Before(now.Add(-24 * time.Hour)) {
					t = t.AddDate(1, 0, 0)
				}
				return t
			}
		}
		if d := spokenDuration(rest); d > 0 {
			return now.Add(d)
		}
	}
	return time.Time{}
}

// spokenDuration adds up "5d 3h 59m", "131h2m3s" or "6 days, 2 hours".
func spokenDuration(s string) time.Duration {
	var sum time.Duration
	for {
		m := durationRe.FindStringSubmatchIndex(s)
		if m == nil {
			return sum
		}
		n, err := strconv.ParseFloat(s[m[2]:m[3]], 64)
		if err != nil {
			return sum
		}
		unit := map[byte]time.Duration{'d': 24 * time.Hour, 'h': time.Hour, 'm': time.Minute, 's': time.Second}[strings.ToLower(s[m[4]:m[5]])[0]]
		sum += time.Duration(n * float64(unit))
		s = s[m[5]:]
	}
}
