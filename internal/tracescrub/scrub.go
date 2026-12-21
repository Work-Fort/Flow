// SPDX-License-Identifier: Apache-2.0

// Package tracescrub redacts secrets from worker trace events before Flow
// stores them. Flow does not rely on the worker's own scrubbing: every event is
// scrubbed here, on its own, whatever the worker says it did.
package tracescrub

import (
	"regexp"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Kinds of redaction, as counted on the attempt.
const (
	KindPEM       = "pem_private_key"
	KindJWT       = "jwt"
	KindAuth      = "authorization"
	KindBearer    = "bearer"
	KindSharkfin  = "sharkfin_key"
	KindFlow      = "flow_key"
	KindGitHub    = "github_token"
	KindAnthropic = "anthropic_key"
	KindSK        = "sk_key"
	KindAWS       = "aws_key"
)

type rule struct {
	kind string
	re   *regexp.Regexp
}

// The order matters: a longer, more specific form is redacted before a prefix
// that is part of it. Redaction markers match none of the rules.
var rules = []rule{
	{KindPEM, regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)},
	{KindJWT, regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)},
	{KindAuth, regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:(?:bearer|basic|token|negotiate)\s+)?[^\s"',;]+`)},
	{KindBearer, regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)},
	{KindAnthropic, regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{6,}`)},
	{KindSK, regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)},
	{KindSharkfin, regexp.MustCompile(`sfk_[A-Za-z0-9_-]{6,}`)},
	{KindFlow, regexp.MustCompile(`flk_[A-Za-z0-9_-]{6,}`)},
	{KindGitHub, regexp.MustCompile(`(?:ghp_|github_pat_)[A-Za-z0-9_]{6,}`)},
	{KindAWS, regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
}

// Text redacts s and adds what it redacted to counts (when not nil).
func Text(s string, counts map[string]int) string {
	for _, r := range rules {
		s = r.re.ReplaceAllStringFunc(s, func(string) string {
			if counts != nil {
				counts[r.kind]++
			}
			return "[REDACTED:" + r.kind + "]"
		})
	}
	return s
}

// Event returns a scrubbed copy of ev and the redaction counts. Every string
// of the event is scrubbed, map keys and structured values included, and the
// markers next to redacted text say so.
func Event(ev *adjutantv1.WorkerTraceEvent) (*adjutantv1.WorkerTraceEvent, map[string]int) {
	out := proto.Clone(ev).(*adjutantv1.WorkerTraceEvent)
	counts := map[string]int{}
	walk(out.ProtoReflect(), counts)
	if len(counts) == 0 {
		return out, nil
	}
	mark := func(m **adjutantv1.WorkerTraceMarkers) {
		if *m == nil {
			*m = &adjutantv1.WorkerTraceMarkers{}
		}
		(*m).Redacted = true
	}
	switch b := out.Body.(type) {
	case *adjutantv1.WorkerTraceEvent_Start:
		mark(&b.Start.TaskMarkers)
	case *adjutantv1.WorkerTraceEvent_AssistantText:
		mark(&b.AssistantText.Markers)
	case *adjutantv1.WorkerTraceEvent_ToolCall:
		mark(&b.ToolCall.Markers)
	case *adjutantv1.WorkerTraceEvent_ToolResult:
		mark(&b.ToolResult.Markers)
	case *adjutantv1.WorkerTraceEvent_FinalAnswer:
		mark(&b.FinalAnswer.Markers)
	}
	return out, counts
}

func walk(m protoreflect.Message, counts map[string]int) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsMap():
			old := v.Map()
			var keys []protoreflect.MapKey
			var vals []protoreflect.Value
			old.Range(func(k protoreflect.MapKey, mv protoreflect.Value) bool {
				keys, vals = append(keys, k), append(vals, mv)
				return true
			})
			for i, k := range keys {
				old.Clear(k)
				nk := k
				if fd.MapKey().Kind() == protoreflect.StringKind {
					nk = protoreflect.ValueOfString(Text(k.String(), counts)).MapKey()
				}
				old.Set(nk, scrubValue(fd.MapValue(), vals[i], counts))
			}
		case fd.IsList():
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				l.Set(i, scrubValue(fd, l.Get(i), counts))
			}
		default:
			m.Set(fd, scrubValue(fd, v, counts))
		}
		return true
	})
}

func scrubValue(fd protoreflect.FieldDescriptor, v protoreflect.Value, counts map[string]int) protoreflect.Value {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(Text(v.String(), counts))
	case protoreflect.MessageKind, protoreflect.GroupKind:
		walk(v.Message(), counts)
	}
	return v
}
