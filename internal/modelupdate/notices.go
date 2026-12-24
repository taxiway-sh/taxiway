package modelupdate

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// UnreadNotice is a ChatGPT retirement notice the parser cannot read
// unambiguously. It changes no model's lifecycle: a person reads it, and the
// rest of the update goes on.
type UnreadNotice struct{ Heading, Text, Reason string }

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
// names or, when the heading does not identify its models, any it mentions.
func (n UnreadNotice) concerns(id string) bool {
	if models := n.models(); models != nil {
		return slices.Contains(models, id)
	}
	return mention(id).MatchString(n.Heading + " " + n.Text)
}

var linkTarget = regexp.MustCompile(`\]\([^)]*\)`)
var sentenceEnd = regexp.MustCompile(`[.!?:;]\s`)
var lifecycleWord = regexp.MustCompile(`(?i)\b(?:retir|remov|discontinu|deprecat)`)
var anyModel = regexp.MustCompile(`(?i)\bgpt-[0-9]`)

// announcesRetirement detects the end of a named model in wordings the
// templates do not cover, so that an unknown one is reported instead of missed:
// a heading about it, a future removal, or a dated one ("On <date>, ...").
// Summaries of past retirements put the date last and are not announcements.
func announcesRetirement(heading, text string) bool {
	if lifecycleWord.MatchString(heading) && anyModel.MatchString(heading) {
		return true
	}
	for _, sentence := range sentenceEnd.Split(text, -1) {
		if anyModel.MatchString(sentence) && (futureRemoval.MatchString(sentence) || datedRemoval.MatchString(sentence)) {
			return true
		}
	}
	return false
}

var futureRemoval = regexp.MustCompile(`(?i)\bwill (?:be (?:removed|discontinued|deprecated)|no longer be available)\b`)
var datedRemoval = regexp.MustCompile(`(?i)\bon [a-z]+ [0-9]{1,2}, [0-9]{4},.*\b(?:retire|remove|discontinue|deprecate)[sd]\b`)

// replacement is a model the page tells readers to move to.
var replacement = regexp.MustCompile("(?:[Cc]hoose|→) [*`]*" + modelName + "[*`]*(?: \\([*`]*" + modelName + "[*`]*\\))?")

const modelName = `(?i:gpt)-[0-9]+(?:\.[0-9]+)*(?:[ -][A-Z][a-z]+|-[a-z]+)*`

// otherModel matches what follows a model's name (replaced by "\x00") when the
// text means another one: a longer name ("GPT-5.5 Pro") or a list that omits
// the version ("GPT-5.6 Sol and Luna").
var otherModel = regexp.MustCompile("\x00[*`]*(?:[ -][A-Z0-9]|-[a-z]|\\.[0-9]| (?:pro|mini|nano|codex)\\b|(?:,|/|,? (?:and|or|&)) ?[*`]*[A-Z])")

// settled reports whether every model the notice is about is already retired in
// the catalog, so no reading of it could change anything. Any trace of another
// model keeps the notice open, unless it is only offered as a replacement: a
// needless review costs less than a missed retirement.
func (n UnreadNotice) settled(retired map[string]bool) bool {
	models := n.models()
	if len(models) == 0 {
		return false
	}
	for _, id := range models {
		if !retired[id] {
			return false
		}
	}
	for _, sentence := range sentenceEnd.Split(linkTarget.ReplaceAllString(n.Text, "]")+" ", -1) {
		for _, id := range models {
			sentence = mention(id).ReplaceAllString(sentence, "\x00")
		}
		if !lifecycleWord.MatchString(sentence) {
			sentence = replacement.ReplaceAllString(sentence, "")
		} else if !strings.Contains(sentence, "\x00") {
			// "It retires on ..." may refer to any model named before it.
			return false
		}
		if anyModel.MatchString(sentence) || otherModel.MatchString(sentence) {
			return false
		}
	}
	return true
}

// title is the heading as quoted in the report: untrusted page text, kept short
// and unable to close its code span.
func (n UnreadNotice) title() string {
	title := []rune(strings.ReplaceAll(n.Heading, "`", ""))
	if len(title) == 0 {
		return "text before the first heading"
	}
	if len(title) > 120 {
		title = append(title[:120], '…')
	}
	return "`" + string(title) + "`"
}
