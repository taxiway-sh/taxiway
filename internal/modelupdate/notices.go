package modelupdate

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// UnreadNotice is a ChatGPT retirement notice the parser cannot read
// unambiguously. It changes no model's lifecycle: a person reads it, and the
// rest of the update goes on. Parent holds the headings above its own.
type UnreadNotice struct{ Parent, Heading, Text, Reason string }

// readNotices lists the notices a person has read: the key, then the IDs of the
// models the notice retires, or "none". No wording rule can tell which models a
// notice retires, nor that a person acted on it.
//
//go:embed read-notices.txt
var readNotices string

// key identifies the notice by its exact words: a reworded notice is new.
func (n UnreadNotice) key() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(n.Parent+"\n"+n.Heading+"\n"+n.Text)))[:12]
}

const modelID = `gpt-[0-9]+(?:\.[0-9]+)*(?:-[a-z0-9]+)*`

var readNoticeLine = regexp.MustCompile(`^([0-9a-f]{12})\s+(none|` + modelID + `(?:,` + modelID + `)*)(?:\s+#.*)?$`)

// parseReadNotices returns the model IDs of each key. A line it cannot read, or
// a second line for one key, is an error: skipping either could hide a
// retirement behind a mark that does not say what its author meant.
func parseReadNotices(list string) (map[string][]string, error) {
	marks := map[string][]string{}
	for i, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		match := readNoticeLine.FindStringSubmatch(line)
		if match == nil {
			return nil, fmt.Errorf("read-notices.txt line %d: want a key, then model IDs separated by commas or \"none\", then an optional # comment", i+1)
		}
		key, models := match[1], match[2]
		if _, ok := marks[key]; ok {
			return nil, fmt.Errorf("read-notices.txt line %d: second line for %s", i+1, key)
		}
		marks[key] = []string{}
		if models != "none" {
			marks[key] = strings.Split(models, ",")
		}
	}
	return marks, nil
}

// names reports whether the notice names the model. An ID is its display name in
// lower case with hyphens for spaces: "GPT-5.6 Sol" is gpt-5.6-sol. A list may
// give the version once: "GPT-5.6 Sol and Terra" also names gpt-5.6-terra.
func (n UnreadNotice) names(id string) bool {
	const item = `[a-z0-9]+(?:-[a-z0-9]+)*`
	const separator = `(?:, (?:and |or )?| and | or | & |/)`
	parts := strings.SplitN(id, "-", 3) // gpt, version, name
	pattern := regexp.QuoteMeta(parts[0] + "-" + parts[1])
	if len(parts) == 3 {
		name := strings.ReplaceAll(regexp.QuoteMeta(parts[2]), "-", "[ -]")
		pattern += `[ -](?:` + item + separator + `)*` + name
	}
	// The name ends here: neither "GPT-5.6" nor "GPT-5" is in "GPT-5.6-sol".
	named := regexp.MustCompile(`(?:^|[^a-z0-9-])` + pattern + `(?:[.-]?(?:[^a-z0-9.-]|$))`)
	return named.MatchString(strings.ToLower(n.Parent + "\n" + n.Heading + "\n" + n.Text))
}

// isFamily reports whether the ID is only the version of known models, such as
// gpt-5.6 for gpt-5.6-sol, and no model itself.
func isFamily(id string, known []string) bool {
	return strings.Count(id, "-") == 1 && !slices.Contains(known, id) &&
		slices.ContainsFunc(known, func(k string) bool { return strings.HasPrefix(k, id+"-") })
}

// namesLonger reports whether the ID is only the start of a known model that
// the notice names and the mark leaves out: gpt-5.6-codex for "GPT-5.6 Codex Spark".
func (n UnreadNotice) namesLonger(id string, marked, known []string) bool {
	return slices.ContainsFunc(known, func(k string) bool {
		return strings.HasPrefix(k, id+"-") && !slices.Contains(marked, k) && n.names(k)
	})
}

// readChatNotice returns the model and date of a notice that is exactly one of
// chatRetirementTemplates. slugs are the public Codex model IDs.
func readChatNotice(heading, text string, slugs map[string]bool) (id, day string, err error) {
	for _, template := range chatRetirementTemplates {
		match := template.FindStringSubmatch(text)
		if match == nil {
			continue
		}
		group := func(name string) string {
			if i := template.SubexpIndex(name); i >= 0 {
				return match[i]
			}
			return ""
		}
		model := group("model")
		// A qualified heading ("postponed", "tentative") can void its body.
		if !strings.EqualFold(heading, model+" retirement") {
			break
		}
		if day, err = date(group("date")); err != nil {
			return "", "", err
		}
		if clock := group("clock"); clock != "" {
			if err = chatSameUTCDay(clock, group("zone"), group("utc")); err != nil {
				return "", "", err
			}
		}
		// Plain historical version IDs are unambiguous. Suffix names must resolve
		// to an exact public Codex slug; no fuzzy family matching.
		id = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), " ", "-")
		if !chatVersionID.MatchString(id) && !slugs[id] {
			return "", "", fmt.Errorf("ambiguous retirement model %q", model)
		}
		return id, day, nil
	}
	return "", "", fmt.Errorf("unrecognized retirement notice")
}

var lifecycleWord = regexp.MustCompile(`(?i)\b(?:retir|remov|discontinu|deprecat|no longer\b)`)
var anyModel = regexp.MustCompile(`(?i)\bgpt-[0-9]`)

// announcesRetirement detects the end of a named model in wordings the
// templates do not cover, so that an unknown one is reported instead of missed:
// a heading about it, or a sentence that dates or plans it. A past retirement
// with the date last is a summary, not an announcement.
func announcesRetirement(parent, heading, text string) bool {
	if lifecycleWord.MatchString(heading) && anyModel.MatchString(heading) {
		return true
	}
	named := anyModel.MatchString(parent + " " + heading + " " + text)
	for _, sentence := range sentences(text) {
		if !anyModel.MatchString(sentence) && !(named && modelReference.MatchString(sentence)) {
			continue
		}
		if datedRemoval.MatchString(sentence) || plannedRemoval.MatchString(sentence) {
			return true
		}
	}
	return false
}

// sentences keeps a list with the sentence that introduces it, and does not end
// one at "a.m." or "Jan.".
func sentences(text string) []string {
	text = clockDots.ReplaceAllString(text, "${1}m")
	return sentenceBreak.Split(monthDot.ReplaceAllString(text, "$1")+" ", -1)
}

// month is case-sensitive wherever it is used: "may" is no month.
const month = `\b(?-i:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sept?(?:ember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?)\b`

var sentenceBreak = regexp.MustCompile(`[.!?;]\s`)
var clockDots = regexp.MustCompile(`(?i)\b([ap])\.m\.`)
var monthDot = regexp.MustCompile(`\b(Jan|Feb|Mar|Apr|Aug|Sept?|Oct|Nov|Dec)\.`)

// modelReference matches a sentence about models named elsewhere.
var modelReference = regexp.MustCompile(`(?i)^\s*(?:it|they|both)\b|\b(?:this|these|those|both|following) (?:[a-z]+ )?models?\b`)

// plannedRemoval matches a removal to come, whatever its tense.
var plannedRemoval = regexp.MustCompile(`(?i)\bwill (?:be (?:retired|removed|discontinued|deprecated|unavailable)|no longer be available|retire)\b` +
	`|\bwill (?:remove|discontinue|deprecate)\b.*\b(?:gpt-[0-9]|models?\b)` +
	`|\bretir(?:es?|ing)\b.*` + month +
	`|\b(?:is|are) (?:being (?:retired|removed|discontinued)|scheduled (?:for (?:removal|retirement)|to (?:retire|be (?:retired|removed|discontinued))))\b`)
var datedRemoval = regexp.MustCompile(`(?i)\b(?:on|starting|from|after) ` + month + ` [0-9]{1,2}\b.*\b(?:retire|remove|discontinue|deprecate)[sd]\b` +
	`|\b(?:starting|from|after) ` + month + ` [0-9]{1,2}\b.*\bno longer available\b`)

// title is the heading as quoted in the report.
func (n UnreadNotice) title() string {
	if n.Heading == "" {
		return "text before the first heading"
	}
	return quoted(n.Heading)
}

// quoted keeps untrusted page text short and unable to close its code span.
func quoted(text string) string {
	runes := []rune(strings.ReplaceAll(text, "`", ""))
	if len(runes) > 120 {
		runes = append(runes[:120], '…')
	}
	return "`" + string(runes) + "`"
}
