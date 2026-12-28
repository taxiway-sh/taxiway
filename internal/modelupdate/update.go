package modelupdate

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/taxiway-sh/taxiway/internal/modelcatalog"
	"gopkg.in/yaml.v3"
)

func get(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
func value(n *yaml.Node, key string) string {
	v := get(n, key)
	if v == nil {
		return ""
	}
	return v.Value
}
func set(n *yaml.Node, key, val string) bool {
	v := get(n, key)
	if v != nil {
		if v.Value == val {
			return false
		}
		v.Value = val
		v.Tag = "!!str"
		return true
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val})
	return true
}
func clone(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = nil
	for _, v := range n.Content {
		c.Content = append(c.Content, clone(v))
	}
	return &c
}

// UnreadNoticesHeading opens the report section listing retirement notices that
// need a person. The workflow looks for it to fail the run after preparing the
// review.
const UnreadNoticesHeading = "### Retirement notices to review"

// Prepare never writes files. A source error returns no proposed catalog.
// Existing order, comments, routes and defaults are retained, including old models.
func Prepare(original []byte, s Sources, now time.Time) ([]byte, string, bool, error) {
	d, err := Discover(s)
	if err != nil {
		return nil, "", false, err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(original, &doc); err != nil {
		return nil, "", false, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, "", false, fmt.Errorf("catalog must be a mapping")
	}
	var catalog modelcatalog.Catalog
	if err = doc.Decode(&catalog); err != nil {
		return nil, "", false, err
	}
	// Defaults may need an explicit migration in the review PR. Validate model
	// records with the runtime schema, but preserve and report those defaults.
	catalog.Defaults = nil
	validation, err := yaml.Marshal(catalog)
	if err != nil {
		return nil, "", false, err
	}
	if _, err = modelcatalog.Parse(validation); err != nil {
		return nil, "", false, err
	}
	models := get(doc.Content[0], "models")
	if models == nil || models.Kind != yaml.SequenceNode || len(models.Content) == 0 {
		return nil, "", false, fmt.Errorf("catalog must contain models")
	}
	beforeModels := clone(models)
	byName := map[string]*yaml.Node{}
	templates := map[string]*yaml.Node{}
	for _, m := range models.Content {
		if m.Kind != yaml.MappingNode || value(m, "name") == "" || value(m, "provider") == "" || value(m, "upstream") == "" {
			return nil, "", false, fmt.Errorf("invalid model entry")
		}
		name := value(m, "name")
		if byName[name] != nil {
			return nil, "", false, fmt.Errorf("duplicate model %s", name)
		}
		byName[name] = m
		if templates[value(m, "provider")] == nil && value(m, "status") != "retired" {
			templates[value(m, "provider")] = m
		}
	}
	// unrecorded holds the catalog's ChatGPT models without a retirement.
	unrecorded := map[string]bool{}
	inCatalog := map[string]bool{}
	known := []string{} // ChatGPT model IDs of the catalog and the sources
	for _, c := range slices.Concat(d.Candidates, d.Waiting) {
		if c.Provider == "chatgpt" {
			known = append(known, c.Name)
		}
	}
	for _, m := range models.Content {
		if value(m, "provider") != "chatgpt" {
			continue
		}
		id := value(m, "upstream")
		inCatalog[id] = true
		known = append(known, id)
		if value(m, "status") != "retired" && value(m, "retirement_date") == "" {
			unrecorded[id] = true
		}
	}
	// "GPT-5.6 retirement" may retire any gpt-5.6 model: a person reads which.
	for _, id := range slices.Sorted(maps.Keys(d.Read)) {
		if isFamily(id, known) {
			n := d.Read[id]
			n.Reason = "names the family " + id + ", not one model"
			d.Unread = append(d.Unread, n)
			delete(d.Retirements, id)
			d.Notes = slices.DeleteFunc(d.Notes, func(note string) bool { return note == subscriptionNote(id) })
		}
	}
	marks, err := parseReadNotices(readNotices)
	if err != nil {
		return nil, "", false, err
	}
	// A mark still holds its models back once its notice has left the page.
	retiring := map[string]bool{}
	for _, ids := range marks {
		for _, id := range ids {
			retiring[id] = true
		}
	}
	unread := []UnreadNotice{}
	onPage := map[string]bool{}
	for _, n := range d.Unread {
		onPage[n.key()] = true
		ids, marked := marks[n.key()]
		if !marked {
			unread = append(unread, n)
			continue
		}
		note := "Notice " + n.title() + " (" + n.key() + ") was read by a person. Models it retires: " + strings.Join(ids, ", ") + "."
		if len(ids) == 0 {
			note = "Notice " + n.title() + " (" + n.key() + ") was read by a person. It retires no model."
		}
		missing, unknown := []string{}, []string{}
		for _, id := range ids {
			switch {
			case unrecorded[id]:
				missing = append(missing, id)
			case inCatalog[id]:
			case !n.names(id) || isFamily(id, known) || n.namesLonger(id, ids, known):
				unknown = append(unknown, id)
			default:
				note += " " + id + " is not in the catalog and is not added."
			}
		}
		d.Notes = append(d.Notes, note)
		reasons := []string{}
		if len(missing) > 0 {
			reasons = append(reasons, "the catalog records no retirement for "+strings.Join(missing, ", "))
		}
		if len(unknown) > 0 {
			reasons = append(reasons, "no single model of the notice or the catalog has the ID "+strings.Join(unknown, ", "))
		}
		if len(reasons) > 0 {
			n.Reason = "marked as read, but " + strings.Join(reasons, ", and ")
			unread = append(unread, n)
		}
	}
	// The page may drop or reword a notice before the catalog records it.
	unsettled := []string{}
	for key, ids := range marks {
		missing := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !unrecorded[id] })
		if !onPage[key] && len(missing) > 0 {
			unsettled = append(unsettled, "Key `"+key+"`, marked as read and no longer on the page: the catalog records no retirement for "+strings.Join(missing, ", ")+".")
		}
	}
	sort.Strings(unsettled)
	changes := []string{}
	changed := false
	for _, c := range d.Candidates {
		if byName[c.Name] != nil {
			continue
		}
		// An unread notice may retire any ChatGPT model, however it names it.
		if c.Provider == "chatgpt" && (len(unread)+len(unsettled) > 0 || retiring[c.Name]) {
			d.Notes = append(d.Notes, "Skipped "+c.Name+": a retirement notice to review, or marked as retiring it, holds it back.")
			continue
		}
		if r, ok := d.Retirements[c.Name]; ok && r.Status != "active" {
			continue
		}
		template := templates[c.Provider]
		if template == nil {
			d.Notes = append(d.Notes, "Skipped "+c.Name+": no existing "+c.Provider+" route to preserve.")
			continue
		}
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for i := 0; i+1 < len(template.Content); i += 2 {
			key := template.Content[i].Value
			switch key {
			case "provider", "api_base", "api_key", "api", "forward_client_headers":
				m.Content = append(m.Content, clone(template.Content[i]), clone(template.Content[i+1]))
			}
		}
		set(m, "name", c.Name)
		set(m, "upstream", c.Name)
		set(m, "status", "active")
		set(m, "source", c.Source)
		models.Content = append(models.Content, m)
		byName[c.Name] = m
		changed = true
		changes = append(changes, "Added `"+c.Name+"` ("+c.Provider+").")
	}
	for _, m := range models.Content {
		r, ok := d.Retirements[value(m, "upstream")]
		if !ok {
			continue
		}
		provider := value(m, "provider")
		if (r.Scope == "subscription" && provider != "chatgpt") || (r.Scope == "api" && provider != "anthropic") {
			continue
		}
		status := r.Status
		if r.Date != "" {
			dt, _ := time.Parse("2006-01-02", r.Date)
			if !now.Before(dt) {
				status = "retired"
			}
		}
		local := set(m, "status", status)
		if r.Date != "" {
			local = set(m, "retirement_date", r.Date) || local
		}
		// The gateway refuses a model that the catalog does not have: never advise one.
		if r.Replacement != "" && byName[r.Replacement] != nil {
			local = set(m, "replacement", r.Replacement) || local
		} else if r.Replacement != "" {
			d.Notes = append(d.Notes, "Replacement of "+value(m, "name")+" not updated: the source names `"+r.Replacement+"`, which the catalog does not have.")
		}
		if local {
			set(m, "source", r.Source)
		}
		if local {
			changed = true
			changes = append(changes, "Marked `"+value(m, "name")+"` "+status+" ("+r.Scope+", retirement "+r.Date+").")
		}
		if status == "retired" {
			d.Notes = append(d.Notes, "Review orchestrator manifest defaults selecting `"+value(m, "name")+"`; automatic default replacement is intentionally deferred.")
		}
	}
	defaults := get(doc.Content[0], "defaults")
	if defaults != nil {
		for i := 1; i < len(defaults.Content); i += 2 {
			family := defaults.Content[i]
			for j := 1; j < len(family.Content); j += 2 {
				id := family.Content[j].Value
				if m := byName[id]; m != nil && (value(m, "status") == "retired" || value(m, "status") == "deprecated") {
					d.Notes = append(d.Notes, "DEFAULT REQUIRES REVIEW: `"+id+"` remains selected. Choose and validate a replacement explicitly.")
				}
			}
		}
	}
	out := original
	if changed {
		out, err = patchModels(original, beforeModels, models)
		if err != nil {
			return nil, "", false, err
		}
	}
	sort.Strings(changes)
	sort.Strings(d.Notes)
	var report strings.Builder
	report.WriteString("## Model catalog review\n\nPublic-source preparation only; no authenticated inference or account availability checks. Defaults require explicit review. No automerge.\n\n")
	if len(changes) == 0 {
		report.WriteString("No catalog changes.\n\n")
	} else {
		for _, c := range changes {
			fmt.Fprintf(&report, "- %s\n", c)
		}
		report.WriteString("\n")
	}
	if len(unread)+len(unsettled) > 0 {
		report.WriteString(UnreadNoticesHeading + "\n\nThe updater could not read these notices and changed no lifecycle from them. Read each one at its source. In a pull request of your own, record the retirement of its models in the catalog and add a line to `internal/modelupdate/read-notices.txt`: the key, then the IDs of the models it retires separated by commas, or `none`. Until then, no new ChatGPT model is added.\n\n")
		for _, n := range unread {
			fmt.Fprintf(&report, "- %s on [ChatGPT models](%s), under %s, key `%s`: %s.\n", n.title(), ReferenceURLs["chatgpt"], quoted(n.Parent), n.key(), n.Reason)
		}
		for _, line := range unsettled {
			fmt.Fprintf(&report, "- %s\n", line)
		}
		report.WriteString("\n")
	}
	report.WriteString("### Provenance\n\n")
	for _, name := range []string{"codex", "chatgpt", "anthropic", "deprecations", "litellm", "releases"} {
		var data []byte
		switch name {
		case "codex":
			data = s.Codex
		case "chatgpt":
			data = s.ChatGPT
		case "anthropic":
			data = s.Anthropic
		case "deprecations":
			data = s.Deprecations
		case "litellm":
			data = s.LiteLLM
		case "releases":
			data = s.Releases
		}
		url := SourceURLs[name]
		if name == "litellm" {
			url = fmt.Sprintf(LiteLLMURL, "v"+s.PinnedVersion)
		}
		fmt.Fprintf(&report, "- [%s](%s), SHA-256 `%x`\n", name, url, sha256.Sum256(data))
	}
	for _, tag := range sortedFinalReleases(s.ReleaseMetadata) {
		fmt.Fprintf(&report, "- [litellm %s](%s), SHA-256 `%x`\n", tag, fmt.Sprintf(LiteLLMURL, tag), sha256.Sum256(s.ReleaseMetadata[tag]))
	}
	report.WriteString("\n### Uncertainty and review\n\n- Account access, rollout, public snapshots, and catalog absence do not prove general availability or retirement.\n- Existing supported models and defaults are preserved. Validate routing and protocol behavior before merge.\n- OpenAI API lifecycle is separate from ChatGPT subscription lifecycle; this updater creates no API-key routes.\n")
	for _, n := range d.Notes {
		fmt.Fprintf(&report, "- %s\n", n)
	}
	return out, report.String(), changed, nil
}
