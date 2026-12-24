// SPDX-License-Identifier: Apache-2.0
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Format is a file format of a configuration.
type Format string

// The supported formats.
const (
	FormatYAML Format = "yaml"
	FormatJSON Format = "json"
)

// ParseFormat parses a format name ("yaml", "yml" or "json").
func ParseFormat(s string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yaml", "yml", "":
		return FormatYAML, nil
	case "json":
		return FormatJSON, nil
	}
	return "", fmt.Errorf("config: unknown format %q (want yaml or json)", s)
}

// Marshal serializes c in format. The output is deterministic for a
// normalized config and loads back with [Load] or [Parse].
func Marshal(c *Config, format Format) ([]byte, error) {
	if c == nil {
		c = &Config{}
	}
	switch format {
	case FormatJSON:
		data, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(data, '\n'), nil
	case FormatYAML, "":
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(c); err != nil {
			return nil, err
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return nil, fmt.Errorf("config: unknown format %q", format)
}

// TextOptions tune WriteText.
type TextOptions struct {
	// Color adds ANSI colors: green creates, yellow updates, red deletes.
	Color bool
}

const (
	ansiReset  = "\x1b[0m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31m"
	ansiBold   = "\x1b[1m"
)

// WriteText writes a human-readable plan: one line per action ("+ create",
// "~ update", "- delete"), the field changes of updates, and a summary.
func (p *PlanResult) WriteText(w io.Writer, opts TextOptions) error {
	paint := func(color, s string) string {
		if !opts.Color {
			return s
		}
		return color + s + ansiReset
	}
	var b strings.Builder
	if p.Empty() && len(p.NotCompared) == 0 {
		b.WriteString("No changes: the live configuration matches.\n")
	}
	for _, a := range p.Actions {
		label := objectLabel(a.Kind, a.Key)
		var line string
		switch a.Op {
		case OpCreate:
			line = paint(ansiGreen, "+ create "+label)
		case OpUpdate:
			line = paint(ansiYellow, "~ update "+label)
		case OpDelete:
			line = paint(ansiRed, "- delete "+label)
		}
		if a.Destructive {
			line += " " + paint(ansiBold+ansiRed, "(destructive)")
		}
		b.WriteString(line + "\n")
		for _, c := range a.Changes {
			switch {
			case c.Old == nil:
				fmt.Fprintf(&b, "    %s %s: %s\n", paint(ansiGreen, "+"), c.Path, compact(c.New))
			case c.New == nil:
				mark := "-"
				if c.Destructive {
					mark = "- (destructive)"
				}
				fmt.Fprintf(&b, "    %s %s: %s\n", paint(ansiRed, mark), c.Path, compact(c.Old))
			default:
				fmt.Fprintf(&b, "    %s %s: %s -> %s\n", paint(ansiYellow, "~"), c.Path, compact(c.Old), compact(c.New))
			}
		}
	}
	for _, k := range p.Kept {
		fmt.Fprintf(&b, "= keep %s (left out of the export the files come from, or used by something that was)\n", objectLabel(k.Kind, k.Key))
	}
	for _, s := range p.NotCompared {
		b.WriteString(paint(ansiRed, "! not compared: "+s.String()) + "\n")
	}
	s := p.Summary
	fmt.Fprintf(&b, "\nPlan: %d to create, %d to update, %d to delete, %d unchanged", s.Create, s.Update, s.Delete, s.Unchanged)
	if s.Destructive > 0 {
		fmt.Fprintf(&b, " (%d destructive)", s.Destructive)
	}
	if n := len(p.NotCompared); n > 0 {
		fmt.Fprintf(&b, ", %d not compared", n)
	}
	b.WriteString(".\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func compact(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	const limit = 200
	if len(data) > limit {
		return string(data[:limit]) + "..."
	}
	return string(data)
}
