// Package modelupdate prepares reviewable catalog changes from public documents.
package modelupdate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	CodexURL        = "https://raw.githubusercontent.com/openai/codex/main/codex-rs/models-manager/models.json"
	ChatGPTURL      = "https://learn.chatgpt.com/docs/models.md"
	AnthropicURL    = "https://platform.claude.com/docs/en/models/overview.md"
	DeprecationsURL = "https://platform.claude.com/docs/en/about-claude/model-deprecations.md"
	LiteLLMURL      = "https://raw.githubusercontent.com/BerriAI/litellm/%s/model_prices_and_context_window.json"
	ReleasesURL     = "https://api.github.com/repos/BerriAI/litellm/releases?per_page=100"
)

var SourceURLs = map[string]string{"codex": CodexURL, "chatgpt": ChatGPTURL, "anthropic": AnthropicURL, "deprecations": DeprecationsURL, "litellm": LiteLLMURL, "releases": ReleasesURL}

type Sources struct {
	Codex, ChatGPT, Anthropic, Deprecations, LiteLLM, Releases []byte
	PinnedVersion                                              string
	ReleaseMetadata                                            map[string][]byte
}

func (s *Sources) Set(name string, data []byte) error {
	switch name {
	case "codex":
		s.Codex = data
	case "chatgpt":
		s.ChatGPT = data
	case "anthropic":
		s.Anthropic = data
	case "deprecations":
		s.Deprecations = data
	case "litellm":
		s.LiteLLM = data
	case "releases":
		s.Releases = data
	default:
		return fmt.Errorf("unknown source %q", name)
	}
	return nil
}

type Candidate struct{ Name, Provider, Source string }
type Retirement struct{ Status, Date, Replacement, Scope, Source string }
type Discovery struct {
	Candidates  []Candidate
	Waiting     []Candidate
	Retirements map[string]Retirement
	Unread      []UnreadNotice
	Read        map[string]UnreadNotice // the ChatGPT notice behind each retirement read
	Notes       []string
}

// Reference URLs are recorded in the catalog; download URLs remain provenance.
var ReferenceURLs = map[string]string{
	"codex":        "https://github.com/openai/codex/blob/main/codex-rs/models-manager/models.json",
	"chatgpt":      "https://learn.chatgpt.com/docs/models",
	"anthropic":    "https://platform.claude.com/docs/en/models/overview",
	"deprecations": "https://platform.claude.com/docs/en/about-claude/model-deprecations",
}

// chatRetirementTemplates are the known ChatGPT subscription retirement
// notices. A section is read as a notice only when its heading is exactly
// "<model> retirement" and its whole body, normalised, is exactly one of them:
// the notice sentence and its OpenAI API exclusion sentence. A qualifier, a
// second announcement, guidance, a list or any other text leaves the notice
// unread. Both retire the model from Codex signed in with ChatGPT, which is the
// `chatgpt` route, and explicitly leave the OpenAI API out of scope.
var chatRetirementTemplates = []*regexp.Regexp{
	regexp.MustCompile(`^On (?P<date>[A-Z][a-z]+ [0-9]{1,2}, [0-9]{4}), (?P<model>(?i:GPT)-[A-Za-z0-9. -]+?) will retire from ChatGPT, ChatGPT Work, and Codex\. This retirement does not apply to the OpenAI API\.$`),
	regexp.MustCompile(`^(?:Effective|On) (?P<date>[A-Z][a-z]+ [0-9]{1,2}, [0-9]{4})(?:, at (?P<clock>noon|(?:1[0-2]|[1-9])(?::[0-5][0-9])? ?[AaPp]M) (?P<zone>P[DS]?T|E[DS]?T|C[DS]?T|M[DS]?T|UTC|GMT)(?: \((?P<utc>(?:[01]?[0-9]|2[0-3]):[0-5][0-9]) UTC\))?)?, (?P<model>(?i:GPT)-[A-Za-z0-9. -]+?) retire[sd] from Codex for users signed in with ChatGPT\. The OpenAI API and Codex sessions authenticated with an API key (?:aren't|aren\x{2019}t|are not) affected\.$`),
}

// Hours behind UTC for each zone a notice may name.
var chatZoneOffsets = map[string][]int{
	"UTC": {0}, "GMT": {0},
	"EDT": {4}, "EST": {5}, "ET": {4, 5},
	"CDT": {5}, "CST": {6}, "CT": {5, 6},
	"MDT": {6}, "MST": {7}, "MT": {6, 7},
	"PDT": {7}, "PST": {8}, "PT": {7, 8},
}

// chatSameUTCDay fails when a notice's time of day is not the recorded date in
// UTC, or when its UTC conversion disagrees with its zone.
func chatSameUTCDay(clock, zone, utc string) error {
	hour, minute := 0, 0
	switch c := strings.ToUpper(strings.ReplaceAll(clock, " ", "")); c {
	case "NOON":
		hour = 12
	default:
		if _, err := fmt.Sscanf(strings.TrimRight(c, "APM"), "%d:%d", &hour, &minute); err != nil {
			minute = 0
			if _, err = fmt.Sscanf(strings.TrimRight(c, "APM"), "%d", &hour); err != nil {
				return fmt.Errorf("chatgpt: ambiguous retirement time %q", clock)
			}
		}
		hour %= 12
		if strings.HasSuffix(c, "PM") {
			hour += 12
		}
	}
	offsets := chatZoneOffsets[zone]
	if utc != "" {
		var utcHour, utcMinute int
		if _, err := fmt.Sscanf(utc, "%d:%d", &utcHour, &utcMinute); err != nil {
			return fmt.Errorf("chatgpt: ambiguous retirement time %q", utc)
		}
		offset := (utcHour - hour + 24) % 24
		if utcMinute != minute || !slices.Contains(offsets, offset) {
			return fmt.Errorf("chatgpt: retirement time %s %s does not match %s UTC", clock, zone, utc)
		}
		offsets = []int{offset}
	}
	for _, offset := range offsets {
		if hour+offset >= 24 {
			return fmt.Errorf("chatgpt: retirement time %s %s falls on another UTC date", clock, zone)
		}
	}
	return nil
}

// A section whose heading or body names both "effective" and a retirement is
// a notice to parse, whatever its heading, so a near-miss notice is reported
// for review instead of being skipped.
var chatHeadingMark = regexp.MustCompile(`(?m)^#{1,6} `)
var chatEffective = regexp.MustCompile(`(?i)\beffective\b`)
var chatRetire = regexp.MustCompile(`(?i)\bretir`)

// chatNormalise maps CRLF line endings, no-break spaces (U+00A0) and
// non-breaking hyphens (U+2011), and drops zero-width characters (U+200B,
// U+200C, U+200D, U+2060, U+FEFF) before parsing.
var chatNormalise = strings.NewReplacer(
	"\r\n", "\n",
	string(rune(0x00a0)), " ",
	string(rune(0x2011)), "-",
	string(rune(0x200b)), "",
	string(rune(0x200c)), "",
	string(rune(0x200d)), "",
	string(rune(0x2060)), "",
	string(rune(0xfeff)), "",
)
var whitespace = regexp.MustCompile(`\s+`)

func subscriptionNote(id string) string {
	return id + " retirement applies only to ChatGPT/Codex subscriptions; OpenAI API retirement is explicitly excluded. Replacement depends on account/plan and requires review."
}

var chatVersionID = regexp.MustCompile(`^gpt-[0-9.]+$`)
var anthropicID = regexp.MustCompile(`^claude-[a-z0-9-]+$`)

func clean(s string) string { return strings.Trim(strings.TrimSpace(s), "`") }
func table(line string) []string {
	if !strings.HasPrefix(strings.TrimSpace(line), "|") {
		return nil
	}
	parts := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
	for i := range parts {
		parts[i] = clean(parts[i])
	}
	return parts
}
func date(s string) (string, error) {
	t, e := time.Parse("January 2, 2006", s)
	if e != nil {
		return "", fmt.Errorf("ambiguous retirement date %q", s)
	}
	return t.Format("2006-01-02"), nil
}

// Discover requires every source; missing models never imply retirement.
func Discover(s Sources) (Discovery, error) {
	d := Discovery{Retirements: map[string]Retirement{}, Read: map[string]UnreadNotice{}}
	if !finalVersion.MatchString(s.PinnedVersion) {
		return d, fmt.Errorf("litellm: pin must be a final release version")
	}
	for name, data := range map[string][]byte{"codex": s.Codex, "chatgpt": s.ChatGPT, "anthropic": s.Anthropic, "deprecations": s.Deprecations, "litellm": s.LiteLLM, "releases": s.Releases} {
		if len(data) == 0 {
			return d, fmt.Errorf("%s: empty source", name)
		}
	}
	var codex struct {
		Models []struct {
			Slug       string          `json:"slug"`
			Visibility string          `json:"visibility"`
			Modalities []string        `json:"input_modalities"`
			Specialty  json.RawMessage `json:"model_specialty"`
		} `json:"models"`
	}
	if err := json.Unmarshal(s.Codex, &codex); err != nil || len(codex.Models) == 0 {
		return d, fmt.Errorf("codex: invalid models schema")
	}
	if !strings.Contains(string(s.ChatGPT), "# Models") {
		return d, fmt.Errorf("chatgpt: missing Models heading")
	}
	var prices map[string]modelMetadata
	if err := json.Unmarshal(s.LiteLLM, &prices); err != nil || len(prices) == 0 {
		return d, fmt.Errorf("litellm: invalid pricing schema")
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Published  string `json:"published_at"`
		URL        string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(s.Releases, &releases); err != nil || len(releases) == 0 {
		return d, fmt.Errorf("litellm releases: invalid schema")
	}
	stable := ""
	for _, r := range releases {
		if r.Tag == "" || r.URL == "" || r.Published == "" {
			return d, fmt.Errorf("litellm releases: missing required field")
		}
		if _, err := time.Parse(time.RFC3339, r.Published); err != nil {
			return d, err
		}
		if !r.Draft && !r.Prerelease && finalVersion.MatchString(strings.TrimPrefix(r.Tag, "v")) && stable == "" {
			stable = r.Tag + " (" + r.URL + ")"
		}
	}
	if stable == "" {
		return d, fmt.Errorf("litellm releases: no stable release")
	}
	d.Notes = append(d.Notes, "Latest public LiteLLM release: "+stable+". Candidate metadata is checked against pinned LiteLLM v"+s.PinnedVersion+".")
	add := func(id, provider, source string) {
		p, ok := prices[id]
		if !ok {
			p, ok = prices[map[string]string{"chatgpt": "openai/", "anthropic": "anthropic/"}[provider]+id]
		}
		expected := provider
		if expected == "chatgpt" {
			expected = "openai"
		}
		if !ok || p.Mode != "chat" || p.Provider != expected {
			d.Waiting = append(d.Waiting, Candidate{id, provider, source})
			note := "Skipped " + id + ": waiting on a LiteLLM release; no matching text/chat metadata in pinned v" + s.PinnedVersion + "."
			found := false
			for _, release := range sortedFinalReleases(s.ReleaseMetadata) {
				if matchingMetadata(s.ReleaseMetadata[release], id, provider) {
					note += " Earliest final release carrying matching metadata: " + release + " (https://github.com/BerriAI/litellm/releases/tag/" + release + "); bump the gateway first."
					found = true
					break
				}
			}
			if !found {
				note += " No newer final release carrying matching metadata was found in the inspected inventory."
			}
			d.Notes = append(d.Notes, note)
			return
		}
		d.Candidates = append(d.Candidates, Candidate{id, provider, source})
	}
	seen := map[string]bool{}
	documented := 0
	for _, m := range codex.Models {
		if m.Slug == "" || m.Visibility == "" || len(m.Modalities) == 0 || len(m.Specialty) == 0 {
			return d, fmt.Errorf("codex: required model fields missing")
		}
		if seen[m.Slug] {
			return d, fmt.Errorf("codex: duplicate slug %s", m.Slug)
		}
		seen[m.Slug] = true
		if m.Visibility != "list" && m.Visibility != "hide" {
			return d, fmt.Errorf("codex: unknown visibility %q", m.Visibility)
		}
		text := false
		for _, v := range m.Modalities {
			text = text || v == "text"
		}
		if m.Visibility == "list" && text && string(m.Specialty) == "null" && strings.Contains(string(s.ChatGPT), "`"+m.Slug+"`") {
			documented++
			add(m.Slug, "chatgpt", ReferenceURLs["chatgpt"])
		}
	}
	if documented == 0 {
		return d, fmt.Errorf("chatgpt: no documented public Codex model IDs; partial document or source mismatch")
	}
	if !strings.Contains(string(s.Anthropic), "# Models overview") {
		return d, fmt.Errorf("anthropic: missing heading")
	}
	apiRow := false
	for _, line := range strings.Split(string(s.Anthropic), "\n") {
		p := table(line)
		if len(p) > 1 && p[0] == "Claude API ID" {
			apiRow = true
			for _, id := range p[1:] {
				if !strings.HasPrefix(id, "claude-") {
					return d, fmt.Errorf("anthropic: malformed API ID %q", id)
				}
				if strings.Contains(id, "mythos") || strings.Contains(id, "preview") {
					d.Notes = append(d.Notes, "Skipped "+id+": specialty or restricted-access model.")
					continue
				}
				add(id, "anthropic", ReferenceURLs["anthropic"])
			}
		}
	}
	if !apiRow {
		return d, fmt.Errorf("anthropic: missing Claude API ID row")
	}
	if !strings.Contains(string(s.Deprecations), "API model name") || !strings.Contains(string(s.Deprecations), "Current state") {
		return d, fmt.Errorf("anthropic deprecations: missing lifecycle table")
	}
	rows := 0
	for _, line := range strings.Split(string(s.Deprecations), "\n") {
		p := table(line)
		if len(p) > 0 && strings.HasPrefix(p[0], "claude-") && len(p) != 4 {
			return d, fmt.Errorf("anthropic deprecations: partial lifecycle row")
		}
		if len(p) == 4 && strings.HasPrefix(p[0], "claude-") {
			rows++
			status := strings.ToLower(p[1])
			if status != "active" && status != "deprecated" && status != "retired" {
				return d, fmt.Errorf("unknown lifecycle state %q", p[1])
			}
			if status == "active" {
				continue
			}
			r := Retirement{Status: status, Scope: "api", Source: ReferenceURLs["deprecations"]}
			if p[3] != "To be announced" {
				v, e := date(p[3])
				if e != nil {
					return d, e
				}
				r.Date = v
			}
			if status == "retired" && r.Date == "" {
				return d, fmt.Errorf("retired model has no date")
			}
			d.Retirements[p[0]] = r
		}
	}
	if rows == 0 {
		return d, fmt.Errorf("anthropic deprecations: empty lifecycle table")
	}
	for _, line := range strings.Split(string(s.Deprecations), "\n") {
		p := table(line)
		if len(p) == 3 && strings.HasPrefix(p[1], "claude-") {
			r, ok := d.Retirements[p[1]]
			if !ok {
				continue
			}
			dt, e := date(p[0])
			if e != nil {
				return d, e
			}
			if dt != r.Date {
				return d, fmt.Errorf("conflicting retirement dates for %s", p[1])
			}
			if !strings.HasPrefix(p[2], "claude-") {
				return d, fmt.Errorf("invalid replacement")
			}
			// "A or B" is a choice for the reviewer, not a replacement ID.
			if !anthropicID.MatchString(p[2]) {
				d.Notes = append(d.Notes, "No replacement recorded for "+p[1]+": the source names no single model ("+strings.ReplaceAll(p[2], "`", "")+").")
				continue
			}
			r.Replacement = p[2]
			d.Retirements[p[1]] = r
		}
	}
	// Check each Markdown section independently: one understood announcement
	// must never hide another or lend it an API-scope disclaimer.
	page := chatNormalise.Replace(string(s.ChatGPT))
	marks := chatHeadingMark.FindAllString(page, -1)
	headings := [7]string{}
	reported := 0 // level of the unread section this one is under
	for i, section := range chatHeadingMark.Split(page, -1) {
		// Text before the first heading has no heading of its own.
		heading, body := "", section
		if i > 0 {
			heading, body, _ = strings.Cut(section, "\n")
		}
		// Markdown wraps sentences at arbitrary points.
		heading = strings.TrimSpace(whitespace.ReplaceAllString(heading, " "))
		text := strings.TrimSpace(whitespace.ReplaceAllString(body, " "))
		parent, level := "", 0
		if i > 0 {
			level = len(marks[i-1]) - 1
			clear(headings[level:])
			parent = strings.Join(strings.Fields(strings.Join(headings[:level], " ")), " ")
			headings[level] = heading
		}
		if level <= reported {
			reported = 0
		}
		// Historical summaries and links are not primary announcements. A
		// retirement heading, a future announcement or an effective or dated
		// retirement always requires parsing.
		effective := (chatEffective.MatchString(heading) && chatRetire.MatchString(heading)) || (chatEffective.MatchString(text) && chatRetire.MatchString(text))
		lower := strings.ToLower(heading + " " + text)
		if reported == 0 && !effective && !strings.Contains(strings.ToLower(heading), "retirement") && !strings.Contains(lower, "will retire") && !strings.Contains(lower, "will be retired") && !announcesRetirement(parent, heading, text) {
			continue
		}
		id, dt, err := readChatNotice(heading, text, seen)
		if err != nil {
			// The sections under a notice may name its models, each on its own.
			// The page title is above everything and says nothing about them.
			if reported == 0 && level > 1 {
				reported = level
			}
			d.Unread = append(d.Unread, UnreadNotice{Parent: parent, Heading: heading, Text: text, Reason: err.Error()})
			continue
		}
		if old, ok := d.Retirements[id]; ok && old.Date != dt {
			return d, fmt.Errorf("conflicting retirement dates for %s", id)
		}
		d.Retirements[id] = Retirement{Status: "deprecated", Date: dt, Scope: "subscription", Source: ReferenceURLs["chatgpt"]}
		d.Read[id] = UnreadNotice{Parent: parent, Heading: heading, Text: text}
		d.Notes = append(d.Notes, subscriptionNote(id))
	}
	sort.Slice(d.Candidates, func(i, j int) bool { return d.Candidates[i].Name < d.Candidates[j].Name })
	sort.Strings(d.Notes)
	return d, nil
}
