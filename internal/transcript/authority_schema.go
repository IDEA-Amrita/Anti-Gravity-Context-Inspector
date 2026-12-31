package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Authority keys must have one exact spelling even when encoding/json
// would match a second spelling against a struct tag.
func canonicalKeys(o recordObject, names ...string) error {
	for key := range o {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				return ErrMalformedRecord
			}
		}
	}
	return nil
}

// HeaderStep validates an ordinal-bearing hint. Source and type remain
// optional in legacy logs. A matching generation also requires both.
func HeaderStep(ctx context.Context, b []byte) (int, error) {
	o, e := parseRecordObjectContext(ctx, b)
	if e != nil {
		return 0, e
	}
	id, e := readIdentity(b, o, false)
	if e != nil {
		return 0, e
	}
	return *id.Step, nil
}

func readIdentity(b []byte, o recordObject, required bool) (identity, error) {
	var id identity
	if e := canonicalKeys(o, "step_index", "source", "type"); e != nil {
		return id, e
	}
	v, ok := o["step_index"]
	if !ok || bytes.Equal(b[v.start:v.end], []byte("null")) {
		return id, ErrMalformedRecord
	}
	// The strict object already gives us exact, validated member spans.
	// Avoid another scan through the payload just to project its header.
	if err := json.Unmarshal(b[v.start:v.end], &id.Step); err != nil {
		return id, errors.Join(ErrMalformedRecord, err)
	}
	for _, name := range []string{"source", "type"} {
		span, present := o[name]
		if !present {
			if required {
				return id, ErrMalformedRecord
			}
			continue
		}
		raw := b[span.start:span.end]
		if raw[0] != 34 {
			return id, ErrMalformedRecord
		}
		var text string
		if bytes.IndexByte(raw, '\\') < 0 {
			text = string(raw[1 : len(raw)-1])
		} else if err := json.Unmarshal(raw, &text); err != nil {
			return id, errors.Join(ErrMalformedRecord, err)
		}
		if name == "source" {
			id.Source = text
		} else {
			id.Type = text
		}
	}
	if id.Step == nil || required && (id.Source == "" || id.Type == "") {
		return id, ErrMalformedRecord
	}
	return id, nil
}

// Validate member names in wire order, before any map decoder can collapse
// them. Nested argument keys are application data and keep their semantics.
func validateCalls(ctx context.Context, b []byte) error {
	if len(b) == 0 || b[0] != 91 {
		return ErrFullFieldType
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if _, e := d.Token(); e != nil {
		return ErrFullFieldType
	}
	for d.More() {
		if e := ctx.Err(); e != nil {
			return e
		}
		if tok, e := d.Token(); e != nil || tok != json.Delim(123) {
			return ErrFullFieldType
		}
		seenName, seenArgs := false, false
		for d.More() {
			if e := ctx.Err(); e != nil {
				return e
			}
			key, e := d.Token()
			if e != nil {
				return ErrFullFieldType
			}
			name, ok := key.(string)
			if !ok {
				return ErrFullFieldType
			}
			// Decode each supplied member directly into the consumer type.
			// A pointer distinguishes an explicit null from an absent string.
			var call ToolCall
			switch {
			case strings.EqualFold(name, "name"):
				var label *string
				if name != "name" || seenName || d.Decode(&label) != nil || label == nil {
					return ErrFullFieldType
				}
				seenName = true
			case strings.EqualFold(name, "args"):
				if name != "args" || seenArgs || d.Decode(&call.Args) != nil || call.Args == nil {
					return ErrFullFieldType
				}
				seenArgs = true
			default:
				var ignored json.RawMessage
				if d.Decode(&ignored) != nil {
					return ErrFullFieldType
				}
			}
		}
		if _, e := d.Token(); e != nil {
			return ErrFullFieldType
		}
	}
	if _, e := d.Token(); e != nil {
		return ErrFullFieldType
	}
	if _, e := d.Token(); e != io.EOF {
		return ErrFullFieldType
	}
	return ctx.Err()
}
