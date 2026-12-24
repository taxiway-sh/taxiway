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

// readNotices lists the notices a person has read, by key. No wording rule can
// tell that a person acted on a notice, so without this list one under an
// unusual heading would fail every run.
//
//go:embed read-notices.txt
var readNotices string

// key identifies the notice by its exact words: a reworded notice is new.
func (n UnreadNotice) key() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(n.Parent+"\n"+n.Heading+"\n"+n.Text)))[:12]
}

// read reports whether a line of the list starts with the notice's key.
func (n UnreadNotice) read(list string) bool {
	for _, line := range strings.Split(list, "\n") {
		if key, _, _ := strings.Cut(strings.TrimSpace(line), " "); key == n.key() {
			return true
		}
	}
	return false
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

var chatHeadingModel = regexp.MustCompile(`^gpt-[0-9.]+(?:[ -][a-z0-9]+)*$`)
var chatHeadingSuffix = regexp.MustCompile(`^[a-z]+$`)
var chatHeadingList = regexp.MustCompile(`,? and |, `)

// models returns the model IDs named by a heading that is exactly
// "<model>[, <model>][ and <model>] retirement", where a later model may omit
// the version it shares with the first ("GPT-5.6 Sol and Terra retirement").
// It returns nil for any other heading.
func (n UnreadNotice) models() []string {
	names, ok := strings.CutSuffix(strings.ToLower(n.Heading), " retirement")
	if !ok {
		return nil
	}
	ids := []string{}
	version := ""
	for _, name := range chatHeadingList.Split(names, -1) {
		if version != "" && chatHeadingSuffix.MatchString(name) {
			name = version + " " + name
		}
		if !chatHeadingModel.MatchString(name) {
			return nil
		}
		version, _, _ = strings.Cut(name, " ")
		ids = append(ids, strings.ReplaceAll(name, " ", "-"))
	}
	return ids
}

// mention matches a model ID or its display name ("GPT-5.6 Sol").
func mention(id string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b` + strings.ReplaceAll(regexp.QuoteMeta(id), "-", "[ -]") + `\b`)
}

// concerns reports whether the notice may be about this model: one its heading
// names or, unless the heading names only known models, any it mentions.
func (n UnreadNotice) concerns(id string, known []string) bool {
	models := n.models()
	if len(models) > 0 && !slices.ContainsFunc(models, func(model string) bool { return !slices.Contains(known, model) }) {
		return slices.Contains(models, id)
	}
	return n.mentions(id)
}

func (n UnreadNotice) mentions(id string) bool {
	return mention(id).MatchString(n.Parent + " " + n.Heading + " " + n.Text)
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
