package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// maxJSONNestingDepth counts the top-level record object as level one and each
// nested object or array as one additional level. The provisional limit of 128
// accepts ordinary transcript payloads while bounding recursive stack growth.
const maxJSONNestingDepth = 128

const parserContextCheckBytes = 1024

type valueSpan struct {
	start int
	end   int
}

type recordObject map[string]valueSpan

type parseFailure struct {
	kind       DiagnosticKind
	incomplete bool
	cause      error
}

func (e *parseFailure) Error() string { return string(e.kind) }
func (e *parseFailure) Unwrap() error { return e.cause }

type strictJSONParser struct {
	limit            int
	ctx              context.Context
	b                []byte
	i                int
	lastContextCheck int
}

func parseRecordObject(b []byte) (recordObject, error) {
	return parseRecordObjectContext(context.Background(), b)
}

func parseRecordObjectContext(ctx context.Context, b []byte) (recordObject, error) {
	return validateDepth(ctx, b, maxJSONNestingDepth)
}
func validateDepth(ctx context.Context, b []byte, limit int) (recordObject, error) {
	valid, err := validUTF8Context(ctx, b)
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, fmt.Errorf("%w", ErrInvalidUTF8)
	}
	if len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf {
		return nil, &parseFailure{kind: DiagnosticBOM}
	}
	p := strictJSONParser{ctx: ctx, b: b, limit: limit}
	if err := p.skipSpace(); err != nil {
		return nil, err
	}
	if p.i >= len(p.b) {
		return nil, &parseFailure{kind: DiagnosticBlankLine}
	}
	if p.b[p.i] != '{' {
		return nil, &parseFailure{kind: DiagnosticUnsupportedData}
	}
	obj, err := p.parseObject(true, 1)
	if err != nil {
		return nil, err
	}
	if err := p.skipSpace(); err != nil {
		return nil, err
	}
	if p.i != len(p.b) {
		return nil, &parseFailure{kind: DiagnosticMalformedJSON}
	}
	return obj, nil
}

func validUTF8Context(ctx context.Context, b []byte) (bool, error) {
	// Keep cancellation checkpoints while validating entire ASCII runs with
	// the standard library. Carry a split rune into the next chunk.
	for len(b) > parserContextCheckBytes {
		if e := ctx.Err(); e != nil {
			return false, e
		}
		end := parserContextCheckBytes
		for end > parserContextCheckBytes-3 && !utf8.RuneStart(b[end]) {
			end--
		}
		if !utf8.Valid(b[:end]) {
			return false, nil
		}
		b = b[end:]
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return utf8.Valid(b), nil
}

func (p *strictJSONParser) checkContext() error {
	if p.i-p.lastContextCheck < parserContextCheckBytes {
		return nil
	}
	p.lastContextCheck = p.i
	return p.ctx.Err()
}

func (p *strictJSONParser) parseValue(depth int) error {
	if err := p.skipSpace(); err != nil {
		return err
	}
	if err := p.checkContext(); err != nil {
		return err
	}
	if p.i >= len(p.b) {
		return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
	}
	switch p.b[p.i] {
	case '{':
		_, err := p.parseObject(false, depth+1)
		return err
	case '[':
		return p.parseArray(depth + 1)
	case '"':
		return p.parseString()
	case 't':
		return p.parseLiteral("true")
	case 'f':
		return p.parseLiteral("false")
	case 'n':
		return p.parseLiteral("null")
	default:
		return p.parseNumber()
	}
}

// Common unescaped names can reuse immutable literals. The default
// still owns arbitrary keys; spelling and duplicate policy stay exact.
func plainMember(b []byte) string {
	switch string(b) {
	case "step_index":
		return "step_index"
	case "source":
		return "source"
	case "type":
		return "type"
	case "content":
		return "content"
	case "thinking":
		return "thinking"
	case "tool_calls":
		return "tool_calls"
	case "truncated_fields":
		return "truncated_fields"
	default:
		return string(b)
	}
}

func (p *strictJSONParser) parseObject(capture bool, depth int) (recordObject, error) {
	if depth > p.limit {
		return nil, &parseFailure{kind: DiagnosticNestingLimit, cause: ErrJSONNestingLimit}
	}
	if p.i >= len(p.b) || p.b[p.i] != '{' {
		return nil, &parseFailure{kind: DiagnosticMalformedJSON}
	}
	p.i++
	var obj recordObject
	if capture {
		obj = make(recordObject)
	}
	if err := p.skipSpace(); err != nil {
		return nil, err
	}
	if p.i >= len(p.b) {
		return nil, &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
	}
	if p.b[p.i] == '}' {
		p.i++
		return obj, nil
	}
	for {
		if err := p.skipSpace(); err != nil {
			return nil, err
		}
		if p.i >= len(p.b) {
			return nil, &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		if p.b[p.i] != '"' {
			return nil, &parseFailure{kind: DiagnosticMalformedJSON}
		}
		keyStart := p.i
		if err := p.parseString(); err != nil {
			return nil, err
		}
		keyEnd := p.i
		if err := p.skipSpace(); err != nil {
			return nil, err
		}
		if p.i >= len(p.b) {
			return nil, &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		if p.b[p.i] != ':' {
			return nil, &parseFailure{kind: DiagnosticMalformedJSON}
		}
		p.i++
		if err := p.skipSpace(); err != nil {
			return nil, err
		}
		valueStart := p.i
		if err := p.parseValue(depth); err != nil {
			return nil, err
		}
		valueEnd := p.i
		if capture {
			// parseString already checked UTF-8, controls and surrogate pairs.
			// Escape processing is needed only for escaped names. Convert to an
			// owned string so borrowed frame buffers never escape validation.
			name := p.b[keyStart+1 : keyEnd-1]
			var key string
			if bytes.IndexByte(name, '\\') < 0 {
				key = plainMember(name)
			} else {
				var escaped string
				if err := json.Unmarshal(p.b[keyStart:keyEnd], &escaped); err != nil {
					return nil, &parseFailure{kind: DiagnosticInvalidUnicode}
				}
				key = escaped
			}
			if _, exists := obj[key]; exists {
				return nil, &parseFailure{kind: DiagnosticDuplicateKey}
			}
			obj[key] = valueSpan{start: valueStart, end: valueEnd}
		}
		if err := p.skipSpace(); err != nil {
			return nil, err
		}
		if p.i >= len(p.b) {
			return nil, &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		switch p.b[p.i] {
		case ',':
			p.i++
			continue
		case '}':
			p.i++
			return obj, nil
		default:
			return nil, &parseFailure{kind: DiagnosticMalformedJSON}
		}
	}
}

func (p *strictJSONParser) parseArray(depth int) error {
	if depth > p.limit {
		return &parseFailure{kind: DiagnosticNestingLimit, cause: ErrJSONNestingLimit}
	}
	p.i++
	if err := p.skipSpace(); err != nil {
		return err
	}
	if p.i >= len(p.b) {
		return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
	}
	if p.b[p.i] == ']' {
		p.i++
		return nil
	}
	for {
		if err := p.parseValue(depth); err != nil {
			return err
		}
		if err := p.skipSpace(); err != nil {
			return err
		}
		if p.i >= len(p.b) {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		switch p.b[p.i] {
		case ',':
			p.i++
		case ']':
			p.i++
			return nil
		default:
			return &parseFailure{kind: DiagnosticMalformedJSON}
		}
	}
}

func (p *strictJSONParser) parseString() error {
	if p.b[p.i] != '"' {
		return &parseFailure{kind: DiagnosticMalformedJSON}
	}
	p.i++
	for {
		if err := p.checkContext(); err != nil {
			return err
		}
		if p.i >= len(p.b) {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		c := p.b[p.i]
		switch {
		case c == '"':
			p.i++
			return nil
		case c < 0x20:
			return &parseFailure{kind: DiagnosticMalformedJSON}
		case c == '\\':
			p.i++
			if p.i >= len(p.b) {
				return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
			}
			switch p.b[p.i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				p.i++
			case 'u':
				value, err := p.parseHexEscape()
				if err != nil {
					return err
				}
				if 0xd800 <= value && value <= 0xdbff {
					if p.i+2 > len(p.b) {
						return &parseFailure{kind: DiagnosticInvalidUnicode, incomplete: true}
					}
					if p.b[p.i] != '\\' || p.b[p.i+1] != 'u' {
						return &parseFailure{kind: DiagnosticInvalidUnicode}
					}
					p.i += 2
					low, err := p.parseFourHex()
					if err != nil {
						return err
					}
					if low < 0xdc00 || low > 0xdfff {
						return &parseFailure{kind: DiagnosticInvalidUnicode}
					}
				} else if 0xdc00 <= value && value <= 0xdfff {
					return &parseFailure{kind: DiagnosticInvalidUnicode}
				}
			default:
				return &parseFailure{kind: DiagnosticMalformedJSON}
			}
		default:
			_, size := utf8.DecodeRune(p.b[p.i:])
			p.i += size
		}
	}
}

func (p *strictJSONParser) parseHexEscape() (int, error) {
	p.i++ // consume u
	return p.parseFourHex()
}

func (p *strictJSONParser) parseFourHex() (int, error) {
	if p.i+4 > len(p.b) {
		return 0, &parseFailure{kind: DiagnosticInvalidUnicode, incomplete: true}
	}
	v, err := strconv.ParseUint(string(p.b[p.i:p.i+4]), 16, 16)
	if err != nil {
		return 0, &parseFailure{kind: DiagnosticInvalidUnicode}
	}
	p.i += 4
	return int(v), nil
}

func (p *strictJSONParser) parseLiteral(literal string) error {
	remaining := len(p.b) - p.i
	if remaining < len(literal) {
		if string(p.b[p.i:]) == literal[:remaining] {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		return &parseFailure{kind: DiagnosticMalformedJSON}
	}
	if string(p.b[p.i:p.i+len(literal)]) != literal {
		return &parseFailure{kind: DiagnosticMalformedJSON}
	}
	p.i += len(literal)
	return nil
}

func (p *strictJSONParser) parseNumber() error {
	start := p.i
	if p.i < len(p.b) && p.b[p.i] == '-' {
		p.i++
		if p.i == len(p.b) {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
	}
	if p.i >= len(p.b) {
		return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
	}
	if p.b[p.i] == '0' {
		p.i++
	} else if p.b[p.i] >= '1' && p.b[p.i] <= '9' {
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
			if err := p.checkContext(); err != nil {
				return err
			}
		}
	} else {
		return &parseFailure{kind: DiagnosticMalformedJSON}
	}
	if p.i < len(p.b) && p.b[p.i] == '.' {
		p.i++
		if p.i >= len(p.b) {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		if p.b[p.i] < '0' || p.b[p.i] > '9' {
			return &parseFailure{kind: DiagnosticMalformedJSON}
		}
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
			if err := p.checkContext(); err != nil {
				return err
			}
		}
	}
	if p.i < len(p.b) && (p.b[p.i] == 'e' || p.b[p.i] == 'E') {
		p.i++
		if p.i < len(p.b) && (p.b[p.i] == '+' || p.b[p.i] == '-') {
			p.i++
		}
		if p.i >= len(p.b) {
			return &parseFailure{kind: DiagnosticMalformedJSON, incomplete: true}
		}
		if p.b[p.i] < '0' || p.b[p.i] > '9' {
			return &parseFailure{kind: DiagnosticMalformedJSON}
		}
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
			if err := p.checkContext(); err != nil {
				return err
			}
		}
	}
	if p.i == start {
		return &parseFailure{kind: DiagnosticMalformedJSON}
	}
	return nil
}

func (p *strictJSONParser) skipSpace() error {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
			if err := p.checkContext(); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	return nil
}

// TrimJSONSpace preserves invalid delimiters for the strict validator.
func TrimJSONSpace(line []byte) []byte {
	return bytes.Trim(line, " \t\r\n")
}

// ValidateHeader checks the same physical JSON grammar as compact ingestion.
func ValidateHeader(ctx context.Context, line []byte) error {
	_, err := parseRecordObjectContext(ctx, line)
	return err
}
