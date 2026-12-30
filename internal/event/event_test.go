package event

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParse_Valid(t *testing.T) {
	line := `LAB_AGENT_EVENT {"type":"phase","name":"install-go","status":"started"}`
	ev, ok := Parse(line)
	require.True(t, ok)
	require.Equal(t, TypePhase, ev.Type)
	require.Equal(t, "install-go", ev.Fields["name"])
	require.Equal(t, "started", ev.Fields["status"])
}

func TestParse_UnknownType(t *testing.T) {
	line := `LAB_AGENT_EVENT {"type":"custom_future","foo":"bar"}`
	ev, ok := Parse(line)
	require.True(t, ok, "unknown type must not fail")
	require.Equal(t, Type("custom_future"), ev.Type)
	require.Equal(t, "bar", ev.Fields["foo"])
}

func TestParse_FieldsLeaveOutTheEnvelope(t *testing.T) {
	ev, ok := Parse(`LAB_AGENT_EVENT {"type":"phase","lab_name":"demo","ts":"2026-01-02T03:04:05Z","phase":"start"}`)
	require.True(t, ok)
	require.Equal(t, TypePhase, ev.Type)
	require.Equal(t, "demo", ev.LabName)
	require.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ev.Timestamp)
	require.Equal(t, map[string]any{"phase": "start"}, ev.Fields)
}

func TestParse_FieldsKeepWhatCannotBeRead(t *testing.T) {
	ev, ok := Parse(`LAB_AGENT_EVENT {"type":5,"lab_name":null,"ts":"yesterday","phase":"start"}`)
	require.True(t, ok)
	require.Empty(t, ev.Type)
	require.Empty(t, ev.LabName)
	require.WithinDuration(t, time.Now(), ev.Timestamp, time.Minute)
	require.Equal(t, map[string]any{"type": float64(5), "lab_name": nil, "ts": "yesterday", "phase": "start"}, ev.Fields)
}

func TestParse_NotAnEvent(t *testing.T) {
	lines := []string{
		"",
		"regular output line",
		"LAB_AGENT_EVENTnospace",
		"LAB_AGENT_EVENT not-json",
		"LAB_AGENT_EVENT ",
	}
	for _, l := range lines {
		_, ok := Parse(l)
		require.False(t, ok, "expected not-event for: %q", l)
	}
}

func TestJSONLSink(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "events.jsonl")

	sink, err := NewJSONLSink(path)
	require.NoError(t, err)

	ctx := context.Background()
	ev1, _ := Parse(`LAB_AGENT_EVENT {"type":"phase","name":"test","status":"ok"}`)
	ev2, _ := Parse(`LAB_AGENT_EVENT {"type":"exit","code":0}`)

	require.NoError(t, sink.Handle(ctx, ev1))
	require.NoError(t, sink.Handle(ctx, ev2))
	require.NoError(t, sink.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	require.Contains(t, content, `"type":"phase"`)
	require.Contains(t, content, `"type":"exit"`)
}

func TestCollectorSink(t *testing.T) {
	sink := &CollectorSink{}
	ctx := context.Background()
	ev, _ := Parse(`LAB_AGENT_EVENT {"type":"log","msg":"hello"}`)
	require.NoError(t, sink.Handle(ctx, ev))
	require.Len(t, sink.Events, 1)
	require.Equal(t, Type("log"), sink.Events[0].Type)
}

func TestMultiSink(t *testing.T) {
	c1, c2 := &CollectorSink{}, &CollectorSink{}
	multi := NewMultiSink(c1, c2)
	ctx := context.Background()
	ev, _ := Parse(`LAB_AGENT_EVENT {"type":"metric","name":"dur","value":42}`)
	require.NoError(t, multi.Handle(ctx, ev))
	require.Len(t, c1.Events, 1)
	require.Len(t, c2.Events, 1)
}

func TestSplitOutputReadsTheShellHelper(t *testing.T) {
	helper := filepath.Join("..", "..", "infra", "trace", "events.sh")
	output, err := exec.Command("bash", "-c", `source "$1" && lab_emit_phase start && lab_emit_phase done`, "bash", helper).Output()
	require.NoError(t, err)
	sink := &CollectorSink{}

	SplitOutput(context.Background(), bytes.NewReader(output), io.Discard, sink, "stdout")

	require.Len(t, sink.Events, 2)
	for i, phase := range []string{"start", "done"} {
		ev := sink.Events[i]
		require.Equal(t, TypePhase, ev.Type)
		require.Equal(t, "stdout", ev.Source)
		require.Equal(t, phase, ev.Fields["phase"])
		require.NotContains(t, ev.Fields, "source", "only Taxiway knows where it read the line")
		require.WithinDuration(t, time.Now(), ev.Timestamp, time.Minute)
	}
}

func TestSplitOutputReadsPastLongLines(t *testing.T) {
	long := strings.Repeat("x", 200*1024)
	input := "before\r\n" + long + "\n\n" +
		`LAB_AGENT_EVENT {"type":"log","msg":"` + long + `"}` + "\n" +
		"last line without a newline"
	r := strings.NewReader(input)
	var out strings.Builder
	sink := &CollectorSink{}

	SplitOutput(context.Background(), r, &out, sink, "stdout")

	require.Zero(t, r.Len(), "the output must be read to its end")
	// Not require.Equal: a failure would print the long lines.
	require.True(t, out.String() == "before\n"+long+"\n\nlast line without a newline\n", "every other line is forwarded whole and in order")
	require.Len(t, sink.Events, 1)
	require.True(t, sink.Events[0].Fields["msg"] == long, "the long event is kept whole")
	require.Equal(t, "stdout", sink.Events[0].Source)
}

func TestSplitOutputPassesOversizedLinesInParts(t *testing.T) {
	filler := strings.Repeat("x", 3*maxLineSize)
	event := `LAB_AGENT_EVENT {"type":"log","msg":"next"}`
	// The event text inside the first line starts exactly at a part's edge.
	inside := filler[:maxLineSize] + event
	oversizedEvent := `LAB_AGENT_EVENT {"type":"log","msg":"` + filler + `"}`
	r := strings.NewReader(inside + "\n" + oversizedEvent + "\n" + event + "\n" + filler)
	out := &partsWriter{}
	sink := &CollectorSink{}

	SplitOutput(context.Background(), r, out, sink, "stdout")

	require.Zero(t, r.Len(), "the output must be read to its end")
	// Not require.Equal: a failure would print the long lines.
	require.True(t, out.text.String() == inside+"\n"+oversizedEvent+"\n"+filler+"\n", "oversized lines are forwarded unchanged")
	require.LessOrEqual(t, out.largest, maxLineSize+1, "an oversized line is never held whole")
	require.Len(t, sink.Events, 1, "only the line within the limit is an event")
	require.Equal(t, "next", sink.Events[0].Fields["msg"])
}

func TestSplitOutputEventSizeLimit(t *testing.T) {
	eventOfSize := func(size int) string {
		start, end := `LAB_AGENT_EVENT {"type":"log","msg":"`, `"}`
		return start + strings.Repeat("x", size-len(start)-len(end)) + end
	}
	for name, tc := range map[string]struct {
		size   int
		events int
	}{
		"largest event":     {maxLineSize - 1, 1},
		"one byte too long": {maxLineSize, 0},
	} {
		t.Run(name, func(t *testing.T) {
			line := eventOfSize(tc.size) + "\n"
			var out strings.Builder
			sink := &CollectorSink{}

			SplitOutput(context.Background(), strings.NewReader(line), &out, sink, "stdout")

			require.Len(t, sink.Events, tc.events)
			if tc.events == 0 {
				require.True(t, out.String() == line, "the line is forwarded as normal output")
			} else {
				require.Zero(t, out.Len())
			}
		})
	}
}

// partsWriter records what it receives and the size of the largest write.
type partsWriter struct {
	text    strings.Builder
	largest int
}

func (w *partsWriter) Write(p []byte) (int, error) {
	w.largest = max(w.largest, len(p))
	return w.text.Write(p)
}
