// Package event implements the LAB_AGENT_EVENT line protocol and the lab's
// events.jsonl file.
//
// Wire format: a line that a lab script writes on stdout is an event iff it matches:
//
//	^LAB_AGENT_EVENT\s+(.+)$
//
// The captured group is a single-line JSON object. SplitOutput takes a line over
// 1 MiB, newline included, as normal output.
package event

import (
	"encoding/json"
	"strings"
	"time"
)

// Type is the value of the "type" field in an event payload.
type Type string

// TypePhase is the type of an event that marks the start or the end of a step.
const TypePhase Type = "phase"

const prefix = "LAB_AGENT_EVENT"

// Event represents a single parsed event.
type Event struct {
	Type      Type           `json:"type"`
	LabName   string         `json:"lab_name,omitempty"`
	Source    string         `json:"-"` // "stdout": a lab script; "taxiway": Taxiway itself
	Timestamp time.Time      `json:"ts"`
	Fields    map[string]any `json:"-"` // payload without the values read into the fields above
}

// Parse returns (event, true) if line starts with "LAB_AGENT_EVENT", else (_, false).
// Any type is accepted. A type, lab_name or ts that cannot be read stays in Fields.
func Parse(line string) (Event, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, prefix) {
		return Event{}, false
	}
	rest := strings.TrimSpace(line[len(prefix):])
	if rest == "" {
		return Event{}, false
	}

	// rest must be a JSON object
	if !strings.HasPrefix(rest, "{") {
		return Event{}, false
	}

	var fields map[string]any
	if err := json.Unmarshal([]byte(rest), &fields); err != nil {
		// malformed JSON — not an event
		return Event{}, false
	}

	ev := Event{
		Timestamp: time.Now().UTC(),
		Fields:    fields,
	}

	if t, ok := fields["type"].(string); ok {
		ev.Type = Type(t)
		delete(fields, "type")
	}
	if labName, ok := fields["lab_name"].(string); ok {
		ev.LabName = labName
		delete(fields, "lab_name")
	}
	if tsStr, ok := fields["ts"].(string); ok {
		if t, err := time.Parse(time.RFC3339, tsStr); err == nil {
			ev.Timestamp = t
			delete(fields, "ts")
		}
	}

	return ev, true
}
