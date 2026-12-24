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

// settled reports whether every model the notice is about is already retired in
// the catalog, so no reading of it could change anything. A sentence about the
// end of another model keeps the notice open.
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
	for _, sentence := range sentenceEnd.Split(linkTarget.ReplaceAllString(n.Text, "]"), -1) {
		if !lifecycleWord.MatchString(sentence) {
			continue
		}
		for _, id := range models {
			sentence = mention(id).ReplaceAllString(sentence, "")
		}
		if anyModel.MatchString(sentence) {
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
