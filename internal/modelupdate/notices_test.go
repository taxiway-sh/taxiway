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
	if strings.Contains(report, "- `GPT-5.5 retirement` on ") || !strings.Contains(report, "Notice `GPT-5.5 retirement` not read again") {
		t.Fatalf("retired model's notice still needs review:\n%s", report)
	}
}

func TestPrepareReportsNothingOnceEveryNoticeIsRecorded(t *testing.T) {
	catalog := "models:\n" + retiredGPT55 + strings.ReplaceAll(gpt56Models, "STATUS", "retired")
	_, report, _, err := Prepare([]byte(catalog), liveSources(), december24)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(report, UnreadNoticesHeading) {
		t.Fatalf("recorded notices still need review:\n%s", report)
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

func TestUnreadNoticeStaysOpenWhenItMayConcernAnotherModel(t *testing.T) {
	retired := map[string]bool{"gpt-5.5": true, "gpt-5.5-pro": true}
	for _, test := range []struct {
		heading, text string
		want          bool
	}{
		{"GPT-5.5 retirement", "GPT-5.5 retired. Choose GPT-6 Sol.", true},
		{"GPT-5.5 retirement", "GPT-5.5 retired. GPT-5.4 retires next month.", false},
		{"GPT-5.5 retirement", "GPT-5.5 and GPT-6 Sol were removed.", false},
		{"GPT-5.5 retirement", "The following models also retire: GPT-5.6 Luna.", false},
		{"GPT-5.5 retirement", "GPT-5.5 retired. GPT-5.6 Luna is next. It leaves on January 10.", false},
		{"GPT-5.5 retirement", "GPT-5.5 retired. Choose GPT-6 Sol. It retires on January 10.", false},
		{"GPT-5.5 retirement", "GPT-5.5 Pro also retires on January 10.", false},
		{"GPT-5.5 retirement", "GPT-5.5 retired. `gpt-5.5-pro` follows.", false},
		{"GPT-5.5 retirement", "GPT-5.5 and Luna were removed.", false},
		{"GPT-5.5 retirement", "GPT-5.6 Luna will no longer be available after January 10.", false},
		{"GPT-5.5 retirement", "GPT-5.5 retired. Luna will no longer be available after January 10.", false},
		{"GPT-5.5 retirement", "GPT-5.5 retired alongside Luna.", false},
		{"GPT-5.5 and GPT-5.5 Pro retirement", "GPT-5.5 and GPT-5.5 Pro retired.", true},
		{"GPT-5.5 and GPT-5.4 retirement", "Both retired.", false},
		{"Upcoming retirement", "GPT-5.5 retired.", false},
	} {
		if got := (UnreadNotice{Heading: test.heading, Text: test.text}).settled(retired, []string{"Sol", "Luna"}); got != test.want {
			t.Errorf("%q %q settled = %v, want %v", test.heading, test.text, got, test.want)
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
			if warned := strings.Contains(report, "It may concern gpt-6-sol"); warned == test.reported {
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
	if !d.Unread[0].concerns("gpt-6-sol") || d.Unread[0].concerns("gpt-6-luna") {
		t.Fatalf("notice not tied to its model: %#v", d.Unread[0])
	}
}
