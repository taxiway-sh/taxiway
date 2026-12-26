package modelupdate

import (
	"bytes"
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

// setReadNotices replaces the list of notices a person has read.
func setReadNotices(t *testing.T, list string) {
	t.Helper()
	original := readNotices
	t.Cleanup(func() { readNotices = original })
	readNotices = list
}

// The page rewords a notice whenever it likes. That must neither stop the rest
// of the update nor change a lifecycle nobody could read.
func TestPrepareGoesOnPastUnreadNotices(t *testing.T) {
	setReadNotices(t, "")
	catalog := "models:\n" + retiredGPT55 + strings.ReplaceAll(gpt56Models, "STATUS", "active") +
		"  - name: claude-old\n    provider: anthropic\n    upstream: claude-old\n"
	out, report, changed, err := Prepare([]byte(catalog), liveSources(), december24)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if !bytes.HasPrefix(out, []byte(catalog)) {
		t.Fatalf("existing entries changed:\n%s", out)
	}
	if !strings.Contains(string(out), "name: claude-opus-5-5") {
		t.Fatalf("candidate of another provider not added:\n%s", out)
	}
	if !strings.Contains(report, "\n"+UnreadNoticesHeading+"\n") || !strings.Contains(report, "- `GPT-5.6 Sol and Terra retirement` on ") {
		t.Fatalf("unread notice not reported:\n%s", report)
	}
}

func TestPrepareListsAMarkedNoticeUntilItsModelsAreRecorded(t *testing.T) {
	const active = "models:\n  - name: gpt-6-luna\n    provider: chatgpt\n    upstream: gpt-6-luna\n"
	for _, notice := range []UnreadNotice{
		{Parent: "Models", Heading: "GPT-6 Luna retirement", Text: "GPT-6 Luna leaves soon."},
		{Parent: "Models", Heading: "GPT-6 Luna deprecation", Text: "GPT-6 Luna leaves soon."},
		{Parent: "Models", Heading: "Codex updates", Text: "GPT-6 Luna will be removed on January 15."},
	} {
		for _, test := range []struct {
			name, line, catalog string
			listed              bool
		}{
			{"no line", "", active, true},
			{"active", notice.key() + " gpt-6-luna\n", active, true},
			{"deprecated without a date", notice.key() + " gpt-6-luna\n", active + "    status: deprecated\n", true},
			{"dated", notice.key() + " gpt-6-luna\n", active + "    status: deprecated\n    retirement_date: '2027-01-15'\n", false},
			{"retired", notice.key() + " gpt-6-luna # a comment\n", active + "    status: retired\n", false},
			{"retires nothing", notice.key() + " none\n", active, false},
			{"reworded", UnreadNotice{Parent: "Models", Heading: notice.Heading, Text: "Before."}.key() + " none\n", active, true},
		} {
			t.Run(notice.Heading+"/"+test.name, func(t *testing.T) {
				setReadNotices(t, "# comment\n"+test.line)
				s := fixtureSources()
				s.ChatGPT = []byte("# Models\n## " + notice.Heading + "\n" + notice.Text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
				_, report, _, err := Prepare([]byte(test.catalog), s, december24)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(report, UnreadNoticesHeading); got != test.listed {
					t.Fatalf("listed = %v, want %v\n%s", got, test.listed, report)
				}
				if !strings.Contains(report, notice.key()) {
					t.Fatalf("report does not give the key %s:\n%s", notice.key(), report)
				}
			})
		}
	}
}

func TestTheListOfReadNoticesIsValid(t *testing.T) {
	if _, err := parseReadNotices(readNotices); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRejectsAnAmbiguousListOfReadNotices(t *testing.T) {
	const catalog = "models:\n  - name: gpt-5.4\n    provider: chatgpt\n    upstream: gpt-5.4\n"
	for _, test := range []struct{ name, list, want string }{
		{"no models", "0123456789ab\n", "line 1"},
		{"display name", "0123456789ab GPT-6 Luna\n", "line 1"},
		{"IDs separated by a space", "0123456789ab gpt-6-luna gpt-6-sol\n", "line 1"},
		{"space after a comma", "0123456789ab gpt-6-luna, gpt-6-sol\n", "line 1"},
		{"comment without its mark", "0123456789ab gpt-6-luna GPT-6 Luna retirement\n", "line 1"},
		{"none and a model", "0123456789ab none,gpt-6-luna\n", "line 1"},
		{"short key", "# comment\n\n0123456789 none\n", "line 3"},
		{"same line twice", "0123456789ab none\n0123456789ab none\n", "line 2: second line for 0123456789ab"},
		{"corrected on a second line", "0123456789ab gpt-6-luna\nba9876543210 none\n0123456789ab gpt-6-sol\n", "line 3: second line for 0123456789ab"},
	} {
		t.Run(test.name, func(t *testing.T) {
			setReadNotices(t, test.list)
			out, _, changed, err := Prepare([]byte(catalog), fixtureSources(), december24)
			if err == nil || !strings.Contains(err.Error(), "read-notices.txt "+test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
			if out != nil || changed {
				t.Fatalf("catalog proposed from an invalid list:\n%s", out)
			}
		})
	}
}

func TestPrepareKeepsANoticeListedWhenItsMarkNamesNoSuchModel(t *testing.T) {
	const catalog = "models:\n  - name: gpt-5.6-sol\n    provider: chatgpt\n    upstream: gpt-5.6-sol\n    status: retired\n" +
		"  - name: gpt-5.6-codex-spark\n    provider: chatgpt\n    upstream: gpt-5.6-codex-spark\n    status: retired\n"
	notice := UnreadNotice{Parent: "Models", Heading: "GPT-5.6 Sol, Terra, and Codex Spark retirement", Text: "They leave soon, use GPT-6 Sol."}
	for _, test := range []struct {
		ids    string
		listed bool
	}{
		{"gpt-5.6-sol", false},
		{"gpt-5.6-sol,gpt-5.6-terra", false},
		{"gpt-5.6-codex-spark", false},
		{"gpt-5.6-soll", true},
		{"gpt-5.6-sol,gpt-5.6-tera", true},
		{"gpt-6-terra", true},
		{"gpt-5-sol", true},
		{"gpt-5.6", true},
		{"gpt-5.6-codex", true},
	} {
		t.Run(test.ids, func(t *testing.T) {
			setReadNotices(t, notice.key()+" "+test.ids+"\n")
			s := fixtureSources()
			s.ChatGPT = []byte("# Models\n## " + notice.Heading + "\n" + notice.Text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
			_, report, _, err := Prepare([]byte(catalog), s, december24)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(report, UnreadNoticesHeading); got != test.listed {
				t.Fatalf("listed = %v, want %v\n%s", got, test.listed, report)
			}
			if test.listed && !strings.Contains(report, "marked as read, but no single model of the notice or the catalog has the ID ") {
				t.Fatalf("report does not say why:\n%s", report)
			}
		})
	}
}

func TestAMarkedModelStaysListedOnceTheNoticeIsGoneUntilItIsRecorded(t *testing.T) {
	const active = "models:\n  - name: gpt-5.4\n    provider: chatgpt\n    upstream: gpt-5.4\n"
	for _, test := range []struct {
		catalog string
		listed  bool
	}{
		{active, true},
		{active + "    status: deprecated\n", true},
		{active + "    status: deprecated\n    retirement_date: '2027-01-15'\n", false},
		{active + "    status: retired\n", false},
	} {
		setReadNotices(t, "0123456789ab gpt-5.4 # gone\n")
		s := fixtureSources()
		s.ChatGPT = []byte("# Models\n## Choose a model\nChoose `gpt-6-sol`.\n")
		out, report, _, err := Prepare([]byte(test.catalog), s, december24)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(report, UnreadNoticesHeading) && strings.Contains(report, "Key `0123456789ab`"); got != test.listed {
			t.Fatalf("listed = %v, want %v\n%s\n%s", got, test.listed, test.catalog, report)
		}
		if test.listed && strings.Contains(string(out), "gpt-6-sol") {
			t.Fatalf("model added while a mark is not settled:\n%s", out)
		}
	}
}

func TestATruncatedIDDoesNotSettleANotice(t *testing.T) {
	notice := UnreadNotice{Heading: "GPT-5.6 Codex Spark retirement"}
	known := []string{"gpt-5.6-codex-spark"}
	if !notice.namesLonger("gpt-5.6-codex", []string{"gpt-5.6-codex"}, known) {
		t.Error("gpt-5.6-codex accepted for GPT-5.6 Codex Spark")
	}
	both := UnreadNotice{Heading: "GPT-5.6 Codex and Codex Spark retirement"}
	if both.namesLonger("gpt-5.6-codex", []string{"gpt-5.6-codex", "gpt-5.6-codex-spark"}, known) {
		t.Error("both models marked, still rejected")
	}
	other := UnreadNotice{Heading: "GPT-5.6 Codex retirement"}
	if other.namesLonger("gpt-5.6-codex", []string{"gpt-5.6-codex"}, known) {
		t.Error("rejected for a longer name that the notice does not give")
	}
}

func TestANoticeNamesModelsByDisplayNameOrID(t *testing.T) {
	for _, test := range []struct {
		notice UnreadNotice
		id     string
		named  bool
	}{
		{UnreadNotice{Heading: "GPT-6 Sol retirement"}, "gpt-6-sol", true},
		{UnreadNotice{Text: "Replace `gpt-6-sol`."}, "gpt-6-sol", true},
		{UnreadNotice{Text: "GPT-6 Luna and GPT-6 Sol leave."}, "gpt-6-sol", true},
		{UnreadNotice{Text: "GPT-5.4-mini and nano leave."}, "gpt-5.4-nano", true},
		{UnreadNotice{Text: "GPT-6 Sol & Terra leave."}, "gpt-6-terra", true},
		{UnreadNotice{Text: "GPT-5.2 leaves."}, "gpt-5.2", true},
		{UnreadNotice{Parent: "Models GPT-6 Sol", Text: "This model leaves."}, "gpt-6-sol", true},
		{UnreadNotice{Text: "GPT-6 Sol leaves."}, "gpt-6-so", false},
		{UnreadNotice{Text: "GPT-5.2 leaves."}, "gpt-5", false},
		{UnreadNotice{Text: "GPT-6 Luna leaves. GPT-5.6 Sol stays."}, "gpt-6-sol", false},
	} {
		if got := test.notice.names(test.id); got != test.named {
			t.Errorf("%+v names %s = %v, want %v", test.notice, test.id, got, test.named)
		}
	}
}

func TestAMarkCanSettleAModelWithALongerNamedSibling(t *testing.T) {
	known := []string{"gpt-6-sol-fast", "gpt-5.2", "gpt-5.2-codex", "gpt-5.6-sol"}
	for id, want := range map[string]bool{"gpt-6-sol": false, "gpt-5.2": false, "gpt-5.6": true} {
		if got := isFamily(id, known); got != want {
			t.Errorf("isFamily(%s) = %v, want %v", id, got, want)
		}
	}
}

func TestPrepareListsANoticeThatNamesOnlyAFamily(t *testing.T) {
	const text = "On January 15, 2027, GPT-5.6 will retire from ChatGPT, ChatGPT Work, and Codex. This retirement does not apply to the OpenAI API."
	const exact = "  - name: gpt-5.6\n    provider: chatgpt\n    upstream: gpt-5.6\n    status: active\n"
	family := "models:\n" + strings.ReplaceAll(gpt56Models, "STATUS", "active")
	notice := UnreadNotice{Parent: "Models", Heading: "GPT-5.6 retirement", Text: text}
	for _, test := range []struct {
		name, catalog, mark string
		listed              bool
	}{
		{"family", family, "", true},
		{"family, marked before its models are recorded", family, "gpt-5.6-sol,gpt-5.6-terra", true},
		{"family, marked and recorded", strings.ReplaceAll(family, "active", "retired"), "gpt-5.6-sol,gpt-5.6-terra", false},
		{"a model of its own", family + exact, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			setReadNotices(t, "")
			if test.mark != "" {
				setReadNotices(t, notice.key()+" "+test.mark+"\n")
			}
			s := fixtureSources()
			s.ChatGPT = []byte("# Models\n## " + notice.Heading + "\n" + text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
			_, report, _, err := Prepare([]byte(test.catalog), s, december24)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(report, UnreadNoticesHeading); got != test.listed {
				t.Fatalf("listed = %v, want %v\n%s", got, test.listed, report)
			}
			if got := strings.Contains(report, "gpt-5.6 retirement applies only to"); got != (test.name == "a model of its own") {
				t.Fatalf("report says that gpt-5.6 retires: %v\n%s", got, report)
			}
		})
	}
}

func TestAMarkHoldsItsModelBackOnceTheNoticeIsGone(t *testing.T) {
	const catalog = "models:\n  - name: gpt-5.4\n    provider: chatgpt\n    upstream: gpt-5.4\n    status: active\n"
	for _, test := range []struct {
		list  string
		added bool
	}{
		{"", true},
		{"0123456789ab gpt-6-luna\n", true},
		{"0123456789ab gpt-6-luna,gpt-6-sol # gone\n", false},
	} {
		setReadNotices(t, test.list)
		s := fixtureSources()
		s.ChatGPT = []byte("# Models\n## Choose a model\nChoose `gpt-6-sol`.\n")
		out, report, _, err := Prepare([]byte(catalog), s, december24)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), "name: gpt-6-sol"); got != test.added {
			t.Fatalf("%q: gpt-6-sol added = %v, want %v\n%s", test.list, got, test.added, report)
		}
	}
}

func TestPrepareAddsNoModelANoticeMayRetire(t *testing.T) {
	// A new model copies the route of an active one: without gpt-5.4, none could
	// be added and every case would pass for that reason.
	const catalog = "models:\n  - name: gpt-5.5\n    provider: chatgpt\n    upstream: gpt-5.5\n    status: retired\n" +
		"  - name: gpt-5.4\n    provider: chatgpt\n    upstream: gpt-5.4\n    status: active\n"
	for _, test := range []struct {
		name, heading, text, mark string
		added                     bool
	}{
		{"unread, named", "GPT-6 Sol retirement", "It leaves soon.", "", false},
		{"unread, shortened in a list", "Codex updates", "GPT-6 Luna and Sol will be retired.", "", false},
		{"unread, not named", "GPT-5.5 retirement", "GPT-5.5 leaves soon.", "", false},
		{"marked as retiring it", "Codex updates", "GPT-6 Luna and Sol will be retired.", "gpt-6-luna,gpt-6-sol", false},
		{"marked as retiring another", "GPT-5.5 retirement", "GPT-5.5 leaves soon, use GPT-6 Sol.", "gpt-5.5", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			notice := UnreadNotice{Parent: "Models", Heading: test.heading, Text: test.text}
			setReadNotices(t, "")
			if test.mark != "" {
				setReadNotices(t, notice.key()+" "+test.mark+"\n")
			}
			s := fixtureSources()
			s.ChatGPT = []byte("# Models\n## " + test.heading + "\n" + test.text + "\n## Choose a model\nChoose `gpt-6-sol`.\n")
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
	setReadNotices(t, d.Unread[0].key()+" none\n"+d.Unread[1].key()+" gpt-6-sol\n")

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
