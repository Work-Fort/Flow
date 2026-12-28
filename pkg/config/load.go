// SPDX-License-Identifier: Apache-2.0
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Source is where a declared object came from: a file and, for YAML, the
// line of the object.
type Source struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
}

func (s Source) String() string {
	if s.Line > 0 {
		return fmt.Sprintf("%s:%d", s.File, s.Line)
	}
	return s.File
}

// ValidationError is one problem with a declared configuration.
type ValidationError struct {
	Source Source
	Kind   Kind
	Key    string
	Msg    string
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	if e.Source.File != "" {
		b.WriteString(e.Source.String())
		b.WriteString(": ")
	}
	if e.Kind != "" {
		b.WriteString(string(e.Kind))
		if e.Key != "" {
			fmt.Fprintf(&b, " %q", e.Key)
		}
		b.WriteString(": ")
	}
	b.WriteString(e.Msg)
	return b.String()
}

// LoadError holds every problem Load found. Errors are in file order.
type LoadError struct {
	Errors []*ValidationError
}

func (e *LoadError) Error() string {
	msgs := make([]string, len(e.Errors))
	for i, err := range e.Errors {
		msgs[i] = err.Error()
	}
	return fmt.Sprintf("invalid config (%d problem(s)):\n  %s", len(e.Errors), strings.Join(msgs, "\n  "))
}

// Unwrap returns the individual errors.
func (e *LoadError) Unwrap() []error {
	out := make([]error, len(e.Errors))
	for i, err := range e.Errors {
		out[i] = err
	}
	return out
}

// Loaded is a loaded configuration and where each object came from.
type Loaded struct {
	Config *Config
	// Sources maps "<kind>/<key>" to the object's source.
	Sources map[string]Source
}

// configExts are the file extensions Load reads from directories.
var configExts = []string{".yaml", ".yml", ".json"}

// Load reads and validates the configuration in paths. A path is a file or
// a directory; directories are walked recursively in lexical order and every
// .yaml, .yml and .json file in them is read (files whose name starts with
// "." are skipped). A YAML file may hold several documents separated by
// "---"; each document, and each JSON file, has the shape of [Config], and
// all of them are merged. Problems are reported together as a *LoadError.
func Load(paths ...string) (*Config, error) {
	l, err := LoadWithSources(paths...)
	if err != nil {
		return nil, err
	}
	return l.Config, nil
}

// LoadWithSources is [Load], also returning each object's source.
func LoadWithSources(paths ...string) (*Loaded, error) {
	if len(paths) == 0 {
		return nil, errors.New("config: no files given")
	}
	var files []string
	seen := map[string]bool{}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		if !info.IsDir() {
			if !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := d.Name()
			if path != p && strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || !slices.Contains(configExts, strings.ToLower(filepath.Ext(name))) {
				return nil
			}
			if !seen[path] {
				seen[path] = true
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("config: no .yaml, .yml or .json files in %s", strings.Join(paths, ", "))
	}

	b := newBuilder()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		b.addFile(f, data)
	}
	return b.finish()
}

// Parse reads and validates a configuration from data (YAML or JSON; YAML
// may hold several documents). name is used in error messages.
func Parse(name string, data []byte) (*Config, error) {
	b := newBuilder()
	b.addFile(name, data)
	l, err := b.finish()
	if err != nil {
		return nil, err
	}
	return l.Config, nil
}

type builder struct {
	cfg     Config
	sources map[string]Source
	policy  *Source
	errs    []*ValidationError
}

func newBuilder() *builder {
	return &builder{sources: map[string]Source{}}
}

func (b *builder) fail(src Source, kind Kind, key, format string, args ...any) {
	b.errs = append(b.errs, &ValidationError{Source: src, Kind: kind, Key: key, Msg: fmt.Sprintf(format, args...)})
}

func (b *builder) addFile(name string, data []byte) {
	if strings.EqualFold(filepath.Ext(name), ".json") {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		var doc Config
		if err := dec.Decode(&doc); err != nil {
			b.fail(Source{File: name}, "", "", "parse JSON: %v", err)
			return
		}
		if dec.More() {
			b.fail(Source{File: name}, "", "", "parse JSON: more than one value")
			return
		}
		b.addDoc(name, &doc, nil)
		return
	}

	// Decode strictly into the model, and separately into nodes for lines.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	nodes := yaml.NewDecoder(bytes.NewReader(data))
	for n := 1; ; n++ {
		var doc Config
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			b.fail(Source{File: name}, "", "", "parse YAML document %d: %v", n, err)
			return
		}
		var node yaml.Node
		if err := nodes.Decode(&node); err != nil {
			node = yaml.Node{}
		}
		b.addDoc(name, &doc, &node)
	}
}

// itemLines returns the line of each item of the top-level list field in a
// YAML document node, or nil.
func itemLines(doc *yaml.Node, field string) []int {
	if doc == nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	m := doc.Content[0]
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != field {
			continue
		}
		seq := m.Content[i+1]
		lines := make([]int, len(seq.Content))
		for j, item := range seq.Content {
			lines[j] = item.Line
		}
		return lines
	}
	return nil
}

func fieldLine(doc *yaml.Node, field string) int {
	if doc == nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return 0
	}
	m := doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == field {
			return m.Content[i].Line
		}
	}
	return 0
}

func (b *builder) addDoc(file string, doc *Config, node *yaml.Node) {
	src := func(field string, i int) Source {
		s := Source{File: file}
		if lines := itemLines(node, field); i < len(lines) {
			s.Line = lines[i]
		}
		return s
	}
	add := func(kind Kind, key string, s Source) bool {
		id := string(kind) + "/" + key
		if prev, dup := b.sources[id]; dup {
			b.fail(s, kind, key, "declared more than once (first at %s)", prev)
			return false
		}
		b.sources[id] = s
		return true
	}
	for i, p := range doc.Projects {
		s := src("projects", i)
		if b.validKey(s, KindProject, p.Key) && add(KindProject, p.Key, s) {
			b.cfg.Projects = append(b.cfg.Projects, p)
		}
	}
	for i, v := range doc.Vocabularies {
		s := src("vocabularies", i)
		if b.validKey(s, KindVocabulary, v.Key) && add(KindVocabulary, v.Key, s) {
			b.cfg.Vocabularies = append(b.cfg.Vocabularies, v)
		}
	}
	for i, t := range doc.Templates {
		s := src("templates", i)
		if !b.validKey(s, KindTemplate, t.Key) {
			continue
		}
		if IsBuiltinTemplateKey(t.Key) {
			b.fail(s, KindTemplate, t.Key, "is a built-in template, which is read-only and can't be declared (instances and projects may still refer to it)")
			continue
		}
		if add(KindTemplate, t.Key, s) {
			b.cfg.Templates = append(b.cfg.Templates, t)
		}
	}
	for i, in := range doc.Instances {
		s := src("instances", i)
		if b.validKey(s, KindInstance, in.Key) && add(KindInstance, in.Key, s) {
			b.cfg.Instances = append(b.cfg.Instances, in)
		}
	}
	for i, sk := range doc.Skipped {
		s := src("skipped", i)
		switch {
		case !slices.Contains(Kinds, sk.Kind):
			b.fail(s, "", "", "skipped[%d]: unknown kind %q", i, sk.Kind)
		case sk.Key == "":
			b.fail(s, "", "", "skipped[%d]: key is required", i)
		default:
			b.cfg.Skipped = append(b.cfg.Skipped, sk)
		}
	}
	for i, u := range doc.Unresolved {
		s := src("unresolved", i)
		switch {
		case !slices.Contains(Kinds, u.Kind):
			b.fail(s, "", "", "unresolved[%d]: unknown kind %q", i, u.Kind)
		case u.Key == "" || u.Field == "" || u.ID == "":
			b.fail(s, "", "", "unresolved[%d]: key, field and id are required", i)
		default:
			b.cfg.Unresolved = append(b.cfg.Unresolved, u)
		}
	}
	if doc.Policy != nil {
		s := Source{File: file, Line: fieldLine(node, "policy")}
		if b.policy != nil {
			b.fail(s, KindPolicy, "", "declared more than once (first at %s)", *b.policy)
		} else {
			b.policy = &s
			b.sources[string(KindPolicy)+"/"+PolicyKey] = s
			b.cfg.Policy = doc.Policy
		}
	}
}

func (b *builder) validKey(s Source, kind Kind, key string) bool {
	if key == "" {
		b.fail(s, kind, "", "key is required")
		return false
	}
	if err := domain.ValidateKey(key); err != nil {
		b.fail(s, kind, key, "%s", strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
		return false
	}
	return true
}

// unresolved reports whether the files list the reference as an unresolved ID.
func (b *builder) unresolved(kind Kind, key, field, id string) bool {
	return slices.ContainsFunc(b.cfg.Unresolved, func(u UnresolvedReference) bool {
		return u.Kind == kind && u.Key == key && u.Field == field && u.ID == id
	})
}

var (
	stepTypes        = []string{"task", "gate"}
	approvalModes    = []string{"any", "unanimous"}
	instanceStatuses = []string{"active", "paused", "completed", "archived"}
)

func (b *builder) finish() (*Loaded, error) {
	c := &b.cfg
	src := func(kind Kind, key string) Source { return b.sources[string(kind)+"/"+key] }

	vocabs := map[string]bool{}
	for _, v := range c.Vocabularies {
		vocabs[v.Key] = true
	}
	templates := map[string]bool{}
	for _, k := range BuiltinTemplateKeys() {
		templates[k] = true
	}
	for _, t := range c.Templates {
		templates[t.Key] = true
	}
	projects := map[string]bool{}
	for _, p := range c.Projects {
		projects[p.Key] = true
	}
	// Skipped objects exist in Flow, so others may refer to them.
	for _, sk := range c.Skipped {
		switch sk.Kind {
		case KindVocabulary:
			vocabs[sk.Key] = true
		case KindTemplate:
			templates[sk.Key] = true
		case KindProject:
			projects[sk.Key] = true
		}
	}

	for _, v := range c.Vocabularies {
		s := src(KindVocabulary, v.Key)
		if strings.TrimSpace(v.Name) == "" {
			b.fail(s, KindVocabulary, v.Key, "name is required")
		}
		events := map[string]bool{}
		for i, e := range v.Events {
			switch {
			case e.EventType == "":
				b.fail(s, KindVocabulary, v.Key, "events[%d]: event_type is required", i)
			case events[e.EventType]:
				b.fail(s, KindVocabulary, v.Key, "events: event_type %q is declared more than once", e.EventType)
			}
			events[e.EventType] = true
		}
	}

	for _, t := range c.Templates {
		b.checkTemplate(src(KindTemplate, t.Key), t)
	}

	for _, p := range c.Projects {
		s := src(KindProject, p.Key)
		if strings.TrimSpace(p.Name) == "" {
			b.fail(s, KindProject, p.Key, "name is required")
		}
		if strings.TrimSpace(p.ChannelName) == "" {
			b.fail(s, KindProject, p.Key, "channel_name is required")
		}
		if p.Template != "" && !templates[p.Template] && !b.unresolved(KindProject, p.Key, "template", p.Template) {
			b.fail(s, KindProject, p.Key, "template %q is not declared", p.Template)
		}
		if p.Vocabulary != "" && !vocabs[p.Vocabulary] && !b.unresolved(KindProject, p.Key, "vocabulary", p.Vocabulary) {
			b.fail(s, KindProject, p.Key, "vocabulary %q is not declared", p.Vocabulary)
		}
		if p.RetentionDays != nil && *p.RetentionDays < 0 {
			b.fail(s, KindProject, p.Key, "retention_days must not be negative")
		}
	}

	for _, in := range c.Instances {
		s := src(KindInstance, in.Key)
		if strings.TrimSpace(in.Name) == "" {
			b.fail(s, KindInstance, in.Key, "name is required")
		}
		if strings.TrimSpace(in.TeamID) == "" {
			b.fail(s, KindInstance, in.Key, "team_id is required")
		}
		switch {
		case in.Template == "":
			b.fail(s, KindInstance, in.Key, "template is required")
		case !templates[in.Template] && !b.unresolved(KindInstance, in.Key, "template", in.Template):
			b.fail(s, KindInstance, in.Key, "template %q is not declared and is not a built-in template", in.Template)
		}
		if in.Project != "" && !projects[in.Project] && !b.unresolved(KindInstance, in.Key, "project", in.Project) {
			b.fail(s, KindInstance, in.Key, "project %q is not declared", in.Project)
		}
		if in.Status != "" && !slices.Contains(instanceStatuses, in.Status) {
			b.fail(s, KindInstance, in.Key, "status %q must be one of %s", in.Status, strings.Join(instanceStatuses, ", "))
		}
		runtimes := 0
		for i, ic := range in.IntegrationConfigs {
			if ic.AdapterType == "" {
				b.fail(s, KindInstance, in.Key, "integration_configs[%d]: adapter_type is required", i)
			}
			if strings.EqualFold(ic.AdapterType, "runtime") {
				runtimes++
			}
		}
		if runtimes > 1 { // the server refuses it too, but only during the apply
			b.fail(s, KindInstance, in.Key, "integration_configs: only one runtime config is allowed, got %d", runtimes)
		}
		b.checkRules(s, c, in)
	}

	if p := c.Policy; p != nil {
		s := src(KindPolicy, PolicyKey)
		for name, members := range p.Groups {
			if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) {
				b.fail(s, KindPolicy, "", "groups: group name %q must be non-empty without surrounding whitespace", name)
			}
			for _, m := range members {
				if strings.TrimSpace(m) == "" || m != strings.TrimSpace(m) {
					b.fail(s, KindPolicy, "", "groups[%q]: member %q must be non-empty without surrounding whitespace", name, m)
				}
			}
		}
		ids := map[string]bool{}
		for i, r := range p.Rules {
			if r.ID != "" {
				if ids[r.ID] {
					b.fail(s, KindPolicy, "", "rules[%d]: id %q is used more than once", i, r.ID)
				}
				ids[r.ID] = true
			}
			switch {
			case r.ProjectKey == "" && r.Project == "":
				b.fail(s, KindPolicy, "", "rules[%d]: one of project_key or project is required", i)
			case r.ProjectKey != "" && r.Project != "":
				b.fail(s, KindPolicy, "", "rules[%d]: project_key and project are mutually exclusive", i)
			case r.ProjectKey != "" && !projects[r.ProjectKey]:
				b.fail(s, KindPolicy, "", "rules[%d]: project_key %q is not declared", i, r.ProjectKey)
			}
			if len(r.Principals) == 0 {
				b.fail(s, KindPolicy, "", "rules[%d]: principals must not be empty", i)
			}
			if len(r.Capabilities) == 0 {
				b.fail(s, KindPolicy, "", "rules[%d]: capabilities must not be empty", i)
			}
		}
	}

	if err := Normalize(c); err != nil {
		b.fail(Source{}, "", "", "%v", err)
	}
	if len(b.errs) > 0 {
		slices.SortStableFunc(b.errs, func(x, y *ValidationError) int {
			if x.Source.File != y.Source.File {
				return strings.Compare(x.Source.File, y.Source.File)
			}
			return x.Source.Line - y.Source.Line
		})
		return nil, &LoadError{Errors: b.errs}
	}
	return &Loaded{Config: c, Sources: b.sources}, nil
}

// checkRules checks an instance's rules, accepts_items_from and max_wip. A rule may
// create items in another declared instance only if that instance lists
// this one in accepts_items_from; instances that are not declared are
// checked by Flow when the plan is applied.
func (b *builder) checkRules(s Source, c *Config, in Instance) {
	seen := map[string]bool{}
	for _, k := range in.AcceptsItemsFrom {
		if err := domain.ValidateKey(k); err != nil {
			b.fail(s, KindInstance, in.Key, "accepts_items_from: %q is not a valid instance key", k)
		} else if seen[k] {
			b.fail(s, KindInstance, in.Key, "accepts_items_from: %q is listed twice", k)
		}
		seen[k] = true
	}
	if err := domain.ValidateMaxWIP(in.MaxWIP); err != nil {
		b.fail(s, KindInstance, in.Key, "%s", strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
	}
	if err := ruleEvaluators.ValidateRules(in.Rules); err != nil {
		b.fail(s, KindInstance, in.Key, "rules: %s", strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
		return
	}
	for _, key := range domain.CreateTargets(in.Rules) {
		if key == in.Key {
			continue
		}
		for _, other := range c.Instances {
			if other.Key == key && !slices.Contains(other.AcceptsItemsFrom, in.Key) {
				b.fail(s, KindInstance, in.Key, "rules create items in instance %q, which does not list %q in accepts_items_from", key, in.Key)
			}
		}
	}
}

func (b *builder) checkTemplate(s Source, t Template) {
	fail := func(format string, args ...any) { b.fail(s, KindTemplate, t.Key, format, args...) }
	unresolved := func(field, id string) bool { return b.unresolved(KindTemplate, t.Key, field, id) }
	if strings.TrimSpace(t.Name) == "" {
		fail("name is required")
	}
	steps := map[string]bool{}
	for i, st := range t.Steps {
		switch {
		case st.Key == "":
			fail("steps[%d]: key is required", i)
		case steps[st.Key]:
			fail("steps: key %q is declared more than once", st.Key)
		}
		steps[st.Key] = true
		if strings.TrimSpace(st.Name) == "" {
			fail("step %q: name is required", st.Key)
		}
		if !slices.Contains(stepTypes, st.Type) {
			fail("step %q: type %q must be one of %s", st.Key, st.Type, strings.Join(stepTypes, ", "))
		}
	}
	for _, st := range t.Steps {
		if tw := st.TimedWake; tw != nil {
			if strings.TrimSpace(tw.AtField) == "" {
				fail("step %q: timed_wake.at_field is required", st.Key)
			}
			if tw.DefaultTimeUTC != "" && !hhmm.MatchString(tw.DefaultTimeUTC) {
				fail("step %q: timed_wake.default_time_utc %q must be HH:MM (24 h, UTC)", st.Key, tw.DefaultTimeUTC)
			}
		}
		a := st.Approval
		if a == nil {
			continue
		}
		if !slices.Contains(approvalModes, a.Mode) {
			fail("step %q: approval.mode %q must be one of %s", st.Key, a.Mode, strings.Join(approvalModes, ", "))
		}
		if a.RequiredApprovers < 0 {
			fail("step %q: approval.required_approvers must not be negative", st.Key)
		}
		if a.RejectionStep != "" && !steps[a.RejectionStep] && !unresolved(rejectionStepField(st.Key), a.RejectionStep) {
			fail("step %q: approval.rejection_step %q is not a step of this template", st.Key, a.RejectionStep)
		}
	}
	transitions := map[string]bool{}
	for i, tr := range t.Transitions {
		switch {
		case tr.Key == "":
			fail("transitions[%d]: key is required", i)
		case transitions[tr.Key]:
			fail("transitions: key %q is declared more than once", tr.Key)
		}
		transitions[tr.Key] = true
		if !steps[tr.From] && !unresolved(transitionField(tr.Key, "from"), tr.From) {
			fail("transition %q: from %q is not a step of this template", tr.Key, tr.From)
		}
		if !steps[tr.To] && !unresolved(transitionField(tr.Key, "to"), tr.To) {
			fail("transition %q: to %q is not a step of this template", tr.Key, tr.To)
		}
	}
	for i, h := range t.IntegrationHooks {
		if h.Transition != "" && !transitions[h.Transition] && !unresolved(hookTransitionField(h), h.Transition) {
			fail("integration_hooks[%d]: transition %q is not a transition of this template", i, h.Transition)
		}
		if h.AdapterType == "" {
			fail("integration_hooks[%d]: adapter_type is required", i)
		}
		if h.Action == "" {
			fail("integration_hooks[%d]: action is required", i)
		}
	}
}

// hhmm matches a 24 h time of day.
var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
