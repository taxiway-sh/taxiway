package modelupdate

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

const retiredGPT55 = `  - name: gpt-5.5
    provider: chatgpt
    upstream: gpt-5.5
    api: responses
    status: retired
    retirement_date: '2026-10-14'
`

const gpt56Models = `  - name: gpt-5.6-sol
    provider: chatgpt
    upstream: gpt-5.6-sol
    status: STATUS
  - name: gpt-5.6-terra
    provider: chatgpt
    upstream: gpt-5.6-terra
    status: STATUS
`

var december24 = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

func liveSources() Sources {
	s := fixtureSources()
	s.ChatGPT = []byte(liveNotices)
	return s
}

// The page rewords a notice whenever it likes. That must neither stop the rest
// of the update nor change a lifecycle nobody could read.
func TestPrepareGoesOnPastUnreadNotices(t *testing.T) {
	catalog := "models:\n" + retiredGPT55 + strings.ReplaceAll(gpt56Models, "STATUS", "active") +
		"  - name: claude-old\n    provider: anthropic\n    upstream: claude-old\n"
	out, report, changed, err := Prepare([]byte(catalog), liveSources(), december24)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if !bytes.HasPrefix(out, []byte(catalog)) {
		t.Fatalf("existing entries changed:\n%s", out)
	}
	for _, want := range []string{"name: claude-opus-5-5", "name: gpt-6-sol"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(report, "\n"+UnreadNoticesHeading+"\n") || !strings.Contains(report, "- `GPT-5.6 Sol and Terra retirement` on ") {
		t.Fatalf("unread notice not reported:\n%s", report)
	}
}

// Reading the live notices settles them only once the catalog records them.
func TestPrepareReportsNothingOnceEveryNoticeIsReadAndRecorded(t *testing.T) {
	d, err := Discover(liveSources())
	if err != nil || len(d.Unread) != 2 {
		t.Fatalf("notices = %#v, err = %v", d.Unread, err)
	}
	original := readNotices
	t.Cleanup(func() { readNotices = original })
	readNotices = d.Unread[0].key() + " first\n" + d.Unread[1].key() + " second\n"
	for status, reported := range map[string]bool{"active": true, "deprecated": false, "retired": false} {
		catalog := "models:\n" + retiredGPT55 + strings.ReplaceAll(gpt56Models, "STATUS", status)
		_, report, _, err := Prepare([]byte(catalog), liveSources(), december24)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(report, UnreadNoticesHeading); got != reported {
			t.Fatalf("%s: reported = %v, want %v\n%s", status, got, reported, report)
		}
	}
}

func TestPrepareWithholdsCandidatesOfAnUnreadNotice(t *testing.T) {
	const catalog = "models:\n  - name: gpt-6-luna\n    provider: chatgpt\n    upstream: gpt-6-luna\n"
	for _, test := range []struct {
		name, section string
		added         bool
	}{
		{"named by the heading", "## GPT-6 Sol retirement\nGPT-6 Sol leaves soon.\n", false},
		{"mentioned under an unclear heading", "## Upcoming retirement\nGPT-6 Sol leaves soon.\n", false},
		{"only a replacement", "## GPT-6 Luna retirement\nGPT-6 Luna leaves soon, use GPT-6 Sol.\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := fixtureSources()
			s.ChatGPT = []byte("# Models\n" + test.section + "## Choose a model\nChoose `gpt-6-sol`.\n")
			out, report, _, err := Prepare([]byte(catalog), s, december24)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(out), "name: gpt-6-sol"); got != test.added {
				t.Fatalf("gpt-6-sol added = %v, want %v\n%s", got, test.added, report)
			}
		})
	}
}

func TestUnreadNoticeModels(t *testing.T) {
	for heading, want := range map[string][]string{
		"GPT-5.5 retirement":                      {"gpt-5.5"},
		"GPT-5.6 Sol and Terra retirement":        {"gpt-5.6-sol", "gpt-5.6-terra"},
		"GPT-5.6 Sol, Terra, and Luna retirement": {"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"},
		"GPT-5.4 and GPT-5.6 Sol retirement":      {"gpt-5.4", "gpt-5.6-sol"},
		"GPT-5.3-Codex-Spark retirement":          {"gpt-5.3-codex-spark"},
		"GPT-5.5 retirement (postponed)":          nil,
		"Tentative GPT-5.5 retirement":            nil,
		"Upcoming retirement":                     nil,
		"GPT-5.5 retires":                         nil,
		"":                                        nil,
	} {
		if got := (UnreadNotice{Heading: heading}).models(); !slices.Equal(got, want) {
			t.Errorf("%q names %v, want %v", heading, got, want)
		}
	}
}

func TestDiscoverReportsRetirementsInUnknownWordings(t *testing.T) {
	for _, section := range []string{
		"## Codex updates\nOn January 15, 2027, GPT-6 Sol retires from Codex for users signed in with ChatGPT.\n",
		"## Codex updates\nOn January 15, 2027, Codex removed GPT-6 Sol from the model picker.\n",
		"## Codex updates\nGPT-6 Sol will be removed from Codex in January.\n",
		"## GPT-6 Sol deprecation\nGPT-6 Sol leaves soon.\n",
		"## Codex updates\nOn January 15, 2027, the following models will be removed from Codex: GPT-6 Sol, GPT-6 Luna.\n",
		"## Codex updates\nGPT-6 Sol is leaving Codex. It will be removed on January 15.\n",
		"## Codex updates\nOn January 15, 2027, at 10 a.m. PT, GPT-6 Sol retires from Codex.\n",
		"## Codex updates\nOn Jan. 15, 2027, GPT-6 Sol retires from Codex.\n",
		"## Codex updates\nGPT-6 Sol retires from Codex on January 15, 2027.\n",
		"## Codex updates\nGPT-6 Sol is retiring on January 15, 2027.\n",
		"## Codex updates\nGPT-6 Sol is scheduled for removal.\n",
		"## Codex updates\nGPT-6 Sol is leaving Codex. It retires on January 15, 2027.\n",
		"## GPT-6 Sol\nThis model retires from Codex on January 15, 2027.\n",
		"## Codex updates\nOn January 15, 2027, we will remove GPT-6 Sol from Codex.\n",
		"## Codex updates\nStarting January 15, 2027, GPT-6 Sol is no longer available in Codex.\n",
		"## Codex updates\nOn January 15, GPT-6 Sol retires from Codex.\n",
		"## Codex updates\nStarting January 15, GPT-6 Sol is no longer available.\n",
	} {
		s := fixtureSources()
		s.ChatGPT = []byte("# Models\n" + section + "## Choose a model\nChoose `gpt-6-sol`.\n")
		wantOnlyUnread(t, s, "unrecognized retirement notice")
	}
}

func TestPrepareDropsANoticeAPersonHasReadUntilItIsReworded(t *testing.T) {
	const catalog = "models:\n  - name: gpt-6-sol\n    provider: chatgpt\n    upstream: gpt-6-sol\n"
	const text = "GPT-6 Sol retires from Codex on January 15, 2027."
	original := readNotices
	t.Cleanup(func() { readNotices = original })
	for _, test := range []struct {
		name, list, text string
		reported         bool
	}{
		{"not read", "# nothing\n", text, true},
		{"read", "# comment\n" + UnreadNotice{Parent: "Models", Heading: "Codex updates", Text: text}.key() + " Codex updates\n", text, false},
		{"reworded", UnreadNotice{Parent: "Models", Heading: "Codex updates", Text: text}.key() + " Codex updates\n", "GPT-6 Sol retires from Codex on January 10, 2027.", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			readNotices = test.list
			s := fixtureSources()
			s.ChatGPT = []byte("# Models\n## Codex updates\n" + test.text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
			_, report, _, err := Prepare([]byte(catalog), s, december24)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(report, UnreadNoticesHeading); got != test.reported {
				t.Fatalf("reported = %v, want %v\n%s", got, test.reported, report)
			}
			if warned := strings.Contains(report, "It mentions gpt-6-sol"); warned == test.reported {
				t.Fatalf("model without a retirement date named = %v, want %v\n%s", warned, !test.reported, report)
			}
			if key := (UnreadNotice{Parent: "Models", Heading: "Codex updates", Text: test.text}).key(); !strings.Contains(report, key) {
				t.Fatalf("report does not give the key %s:\n%s", key, report)
			}
		})
	}
}

func TestDiscoverIgnoresOrdinaryMentionsOfRemovalAndRetirement(t *testing.T) {
	for _, text := range []string{
		"When GPT-5.5 retires, threads may switch.",
		"GPT-6 Sol will remove unused imports.",
		"GPT-5.5 retired on October 14, 2026, and is no longer available.",
	} {
		s := fixtureSources()
		s.ChatGPT = []byte("# Models\n## Codex updates\n" + text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
		d, err := Discover(s)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Unread) != 0 {
			t.Errorf("%q reported: %#v", text, d.Unread)
		}
	}
}

func TestNoticesWithTheSameWordsUnderDifferentModelsHaveDifferentKeys(t *testing.T) {
	const same = "### Availability\nThis model retires on January 15, 2027.\n"
	s := fixtureSources()
	s.ChatGPT = []byte("# Models\n## GPT-6 Sol\n" + same + "## GPT-6 Luna\n" + same + "## Choose a model\nChoose `gpt-6-sol`.\n")
	d, err := Discover(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Unread) != 2 || d.Unread[0].key() == d.Unread[1].key() {
		t.Fatalf("notices = %#v", d.Unread)
	}
	if !d.Unread[0].mentions("gpt-6-sol") || d.Unread[0].mentions("gpt-6-luna") {
		t.Fatalf("notice not tied to its model: %#v", d.Unread[0])
	}
}

// A list may give each model its own section, and grow later.
func TestSectionsUnderANoticeAreNoticesToo(t *testing.T) {
	const sol = "## Upcoming retirements\n### GPT-6 Sol\nLast day: January 15, 2027.\n"
	const luna = "### GPT-6 Luna\nLast day: January 20, 2027.\n"
	const catalog = "models:\n  - name: gpt-6-luna\n    provider: chatgpt\n    upstream: gpt-6-luna\n"
	page := func(notices string) Sources {
		s := fixtureSources()
		s.ChatGPT = []byte("# Models\n" + notices + "## Choose a model\nChoose `gpt-6-sol`.\n")
		return s
	}
	d, err := Discover(page(sol))
	if err != nil || len(d.Unread) != 2 {
		t.Fatalf("notices = %#v, err = %v", d.Unread, err)
	}
	original := readNotices
	t.Cleanup(func() { readNotices = original })
	readNotices = d.Unread[0].key() + " list\n" + d.Unread[1].key() + " Sol\n"

	out, report, _, err := Prepare([]byte(catalog), page(sol), december24)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(report, UnreadNoticesHeading) || strings.Contains(string(out), "gpt-6-sol") {
		t.Fatalf("read notice reported again, or its model added:\n%s\n%s", out, report)
	}
	_, report, _, err = Prepare([]byte(catalog), page(sol+luna), december24)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, UnreadNoticesHeading) || !strings.Contains(report, "- `GPT-6 Luna` on ") {
		t.Fatalf("model added to the list not reported:\n%s", report)
	}
}

func TestUnreadNoticeConcernsModelsItMentionsUnlessItsHeadingIsClear(t *testing.T) {
	known := []string{"gpt-6-sol", "gpt-6-luna"}
	for _, test := range []struct {
		heading, text string
		want          bool
	}{
		{"GPT-6 Sol retirement", "", true},
		{"GPT-6 Luna retirement", "Use GPT-6 Sol.", false},
		{"GPT-6 Sol model retirement", "", true},
		{"Upcoming retirement", "GPT-6 Sol leaves.", true},
	} {
		if got := (UnreadNotice{Heading: test.heading, Text: test.text}).concerns("gpt-6-sol", known); got != test.want {
			t.Errorf("%q %q concerns gpt-6-sol = %v, want %v", test.heading, test.text, got, test.want)
		}
	}
}
