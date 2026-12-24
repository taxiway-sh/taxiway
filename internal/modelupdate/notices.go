package modelupdate

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// UnreadNotice is a ChatGPT retirement notice the parser cannot read
// unambiguously. It changes no model's lifecycle: a person reads it, and the
// rest of the update goes on.
type UnreadNotice struct {
	Heading, Text, Reason string
	// Planned marks a mention of a coming retirement outside any notice. It
	// needs no review once every model it names has a known retirement.
	Planned bool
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
// names or, when the heading does not identify its models, any it mentions.
func (n UnreadNotice) concerns(id string) bool {
	if models := n.models(); models != nil {
		return slices.Contains(models, id)
	}
	return mention(id).MatchString(n.Heading + " " + n.Text)
}

var linkTarget = regexp.MustCompile(`\]\([^)]*\)`)
var sentenceEnd = regexp.MustCompile(`[.!?:;]\s`)
var lifecycleWord = regexp.MustCompile(`(?i)\b(?:retir|remov|discontinu|deprecat|no longer\b)`)
var anyModel = regexp.MustCompile(`(?i)\bgpt-[0-9]`)

// announcesRetirement detects the end of a named model in wordings the
// templates do not cover, so that an unknown one is reported instead of missed:
// a heading about it, a future removal, or a dated one ("On <date>, ...").
// plansRetirement covers the present tense, which summaries also use.
func announcesRetirement(heading, text string) bool {
	if lifecycleWord.MatchString(heading) && anyModel.MatchString(heading) {
		return true
	}
	named := anyModel.MatchString(heading + " " + text)
	for _, sentence := range sentences(text) {
		model := anyModel.MatchString(sentence)
		if model && datedRemoval.MatchString(sentence) {
			return true
		}
		if futureRemoval.MatchString(sentence) && (model || named && modelReference.MatchString(sentence)) {
			return true
		}
	}
	return false
}

// sentences keeps a list with the sentence that introduces it, and does not end
// one at "a.m.".
func sentences(text string) []string {
	return sentenceBreak.Split(clockDots.ReplaceAllString(text, "${1}m")+" ", -1)
}

var sentenceBreak = regexp.MustCompile(`[.!?;]\s`)
var clockDots = regexp.MustCompile(`(?i)\b([ap])\.m\.`)

// modelReference matches a sentence about models named elsewhere.
var modelReference = regexp.MustCompile(`(?i)^\s*(?:it|they|both)\b|\b(?:this|these|those|both|following) (?:[a-z]+ )?models?\b`)

// plansRetirement reports whether a sentence gives a named model's coming
// retirement in the present tense ("GPT-6 Sol retires on January 15, 2027").
func plansRetirement(sentence string) bool {
	return anyModel.MatchString(sentence) && plannedRemoval.MatchString(sentence)
}

const month = `(?:January|February|March|April|May|June|July|August|September|October|November|December)`

var plannedRemoval = regexp.MustCompile(`(?i)\bretires?\b.*\b` + month + `\b|\b(?:is|are) (?:being (?:retired|removed|discontinued)|scheduled (?:for (?:removal|retirement)|to (?:retire|be (?:retired|removed|discontinued))))\b`)
var fullDate = regexp.MustCompile(month + ` [0-9]{1,2}, [0-9]{4}`)

// known reports whether a planned retirement needs no review: its date has
// passed, or each model it names has a known retirement.
func (n UnreadNotice) known(retiring map[string]bool, now time.Time) bool {
	for _, sentence := range sentences(n.Text) {
		if !plansRetirement(sentence) {
			continue
		}
		if day, err := time.Parse("January 2, 2006", fullDate.FindString(sentence)); err == nil && !now.Before(day) {
			continue
		}
		unknown := false
		rest := namedModel.ReplaceAllStringFunc(replacement.ReplaceAllString(sentence, ""), func(name string) string {
			if !retiring[strings.ReplaceAll(strings.ToLower(name), " ", "-")] {
				unknown = true
			}
			return "\x00"
		})
		if unknown || otherModel.MatchString(rest) {
			return false
		}
	}
	return true
}

var futureRemoval = regexp.MustCompile(`(?i)\bwill (?:be (?:removed|discontinued|deprecated|unavailable)|no longer be available)\b`)
var datedRemoval = regexp.MustCompile(`(?i)\bon [a-z]+ [0-9]{1,2}, [0-9]{4},.*\b(?:retire|remove|discontinue|deprecate)[sd]\b`)

// replacement is a model the page tells readers to move to.
var replacement = regexp.MustCompile("(?:[Cc]hoose|→) [*`]*" + modelName + "[*`]*(?: \\([*`]*" + modelName + "[*`]*\\))?")

var namedModel = regexp.MustCompile(modelName)

const modelName = `(?i:gpt)-[0-9]+(?:\.[0-9]+)*(?:[ -][A-Z][a-z]+|-[a-z]+)*`

// otherModel matches what follows a model's name (replaced by "\x00") when the
// text means another one: a longer name ("GPT-5.5 Pro") or a list that omits
// the version ("GPT-5.6 Sol and Luna").
var otherModel = regexp.MustCompile("\x00[*`]*(?:[ -][A-Z0-9]|-[a-z]|\\.[0-9]| (?:pro|mini|nano|codex)\\b|(?:,|/|,? (?:and|or|&)) ?[*`]*[A-Z])")

// settled reports whether every model the notice is about is already retired in
// the catalog, so no reading of it could change anything. Any trace of another
// model keeps the notice open, unless it is only offered as a replacement: a
// needless review costs less than a missed retirement.
//
// variants are the names that tell models of one version apart ("Sol"), which
// the page may use alone.
func (n UnreadNotice) settled(retired map[string]bool, variants []string) bool {
	models := n.models()
	if len(models) == 0 {
		return false
	}
	for _, id := range models {
		if !retired[id] {
			return false
		}
	}
	others := []*regexp.Regexp{}
	for _, variant := range variants {
		if !slices.ContainsFunc(models, func(id string) bool { return strings.HasSuffix(id, "-"+strings.ToLower(variant)) }) {
			others = append(others, regexp.MustCompile(`\b`+regexp.QuoteMeta(variant)+`\b`))
		}
	}
	// Longest first: "GPT-5.5 Pro" before "GPT-5.5".
	slices.SortFunc(models, func(a, b string) int { return len(b) - len(a) })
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
		if anyModel.MatchString(sentence) || otherModel.MatchString(sentence) ||
			slices.ContainsFunc(others, func(other *regexp.Regexp) bool { return other.MatchString(sentence) }) {
			return false
		}
	}
	return true
}

// modelVariants returns the capitalized last word of each model ID that has one
// after its version: "Sol" for gpt-6-sol. "Codex" also names the product.
func modelVariants(ids []string) []string {
	variants := []string{}
	for _, id := range ids {
		parts := strings.Split(id, "-")
		last := parts[len(parts)-1]
		if len(parts) < 3 || parts[0] != "gpt" || last == "codex" || !chatHeadingSuffix.MatchString(last) {
			continue
		}
		if variant := strings.ToUpper(last[:1]) + last[1:]; !slices.Contains(variants, variant) {
			variants = append(variants, variant)
		}
	}
	return variants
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
