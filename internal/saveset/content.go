package saveset

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// Transform names how a file's bytes are rewritten before they are saved.
type Transform string

const (
	// TransformNone saves the file as it is.
	TransformNone Transform = ""
	// TransformClaudeJSON keeps only the allowlisted keys of ~/.claude.json
	// and redacts secrets inside them.
	TransformClaudeJSON Transform = "claude_json"
	// TransformRedactJSONL redacts secrets inside the JSON strings of an
	// agent transcript, line by line.
	TransformRedactJSONL Transform = "redact_jsonl"
)

const (
	// maxTranscriptLine bounds the memory one transcript line may take.
	maxTranscriptLine = 16 << 20
	// maxClaudeJSON bounds the memory ~/.claude.json may take.
	maxClaudeJSON = 32 << 20
)

// ErrTooLong is returned when a transcript line or ~/.claude.json is too
// large to redact within the memory budget. The file is skipped rather than
// saved unredacted.
var ErrTooLong = errors.New("too large to redact")

// ContentReader yields the bytes a save stores for one file.
type ContentReader struct {
	r        io.Reader
	redacted []string
}

// Content wraps src, a file's raw bytes, in the form a save stores for t. The
// output is deterministic, so the walk and the pack produce the same bytes
// and SHA-256 for an unchanged file.
func Content(t Transform, src io.Reader) *ContentReader {
	c := &ContentReader{}
	switch t {
	case TransformClaudeJSON:
		c.r = &claudeJSONReader{src: src, c: c}
	case TransformRedactJSONL:
		c.r = &jsonlReader{br: bufio.NewReaderSize(src, 64<<10), c: c}
	default:
		c.r = src
	}
	return c
}

func (c *ContentReader) Read(p []byte) (int, error) { return c.r.Read(p) }

// Redacted returns the pattern names redacted so far, in pattern order.
func (c *ContentReader) Redacted() []string { return c.redacted }

func (c *ContentReader) note(names []string) {
	for _, n := range names {
		if !slices.Contains(c.redacted, n) {
			c.redacted = append(c.redacted, n)
		}
	}
	slices.SortFunc(c.redacted, func(a, b string) int { return patternIndex(a) - patternIndex(b) })
}

func patternIndex(name string) int {
	for i, p := range patterns {
		if p.Name == name {
			return i
		}
	}
	return len(patterns)
}

type jsonlReader struct {
	br   *bufio.Reader
	c    *ContentReader
	line []byte
	out  []byte
	eof  bool
}

func (j *jsonlReader) Read(p []byte) (int, error) {
	for len(j.out) == 0 {
		if j.eof {
			return 0, io.EOF
		}
		if err := j.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, j.out)
	j.out = j.out[n:]
	return n, nil
}

func (j *jsonlReader) next() error {
	j.line = j.line[:0]
	for {
		chunk, err := j.br.ReadSlice('\n')
		if len(j.line)+len(chunk) > maxTranscriptLine {
			return fmt.Errorf("transcript line over %d bytes: %w", maxTranscriptLine, ErrTooLong)
		}
		j.line = append(j.line, chunk...)
		switch {
		case err == nil:
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			j.eof = true
		default:
			return err
		}
		break
	}
	out, names := redactJSON(j.line)
	j.c.note(names)
	j.out = out
	return nil
}

type claudeJSONReader struct {
	src  io.Reader
	c    *ContentReader
	out  *bytes.Reader
	done bool
}

func (r *claudeJSONReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		out, err := filterClaudeJSON(r.src)
		if err != nil {
			return 0, err
		}
		redacted, names := redactJSON(out)
		r.c.note(names)
		r.out = bytes.NewReader(redacted)
	}
	if r.out == nil {
		return 0, io.EOF
	}
	return r.out.Read(p)
}

func filterClaudeJSON(src io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(src, maxClaudeJSON+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClaudeJSON {
		return nil, fmt.Errorf("~/.claude.json over %d bytes: %w", maxClaudeJSON, ErrTooLong)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("parse ~/.claude.json: %w", err)
	}
	kept := make(map[string]json.RawMessage, len(claudeJSONKeys))
	for _, k := range claudeJSONKeys {
		if v, ok := all[k]; ok {
			kept[k] = v
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(kept); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// redactJSON rewrites secrets inside the JSON string literals of b and leaves
// every other byte alone, so valid JSON stays valid and a line with nothing
// to redact is returned unchanged. Text outside string literals is never
// rewritten: a secret there would mean b is not JSON, and splicing a marker
// into it could not make it so.
func redactJSON(b []byte) ([]byte, []string) {
	var out []byte
	var names []string
	last := 0
	for i := 0; i < len(b); i++ {
		if b[i] != '"' {
			continue
		}
		end, escaped := stringEnd(b, i)
		if end < 0 {
			break
		}
		lit := b[i : end+1]
		var s string
		if escaped {
			if json.Unmarshal(lit, &s) != nil {
				i = end
				continue
			}
		} else {
			s = string(lit[1 : len(lit)-1])
		}
		red, fired := Redact(s)
		if len(fired) > 0 {
			if out == nil {
				out = make([]byte, 0, len(b))
			}
			out = append(out, b[last:i]...)
			out = appendJSONString(out, red)
			last = end + 1
			names = append(names, fired...)
		}
		i = end
	}
	if out == nil {
		return b, nil
	}
	return append(out, b[last:]...), names
}

// stringEnd returns the index of the quote closing the string literal that
// opens at b[start], and whether the literal holds escapes. It returns -1
// for an unterminated literal.
func stringEnd(b []byte, start int) (int, bool) {
	escaped := false
	for j := start + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			escaped = true
			j++
		case '"':
			return j, escaped
		}
	}
	return -1, escaped
}

func appendJSONString(dst []byte, s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// Encoding a Go string into a bytes.Buffer has no failure path.
	_ = enc.Encode(s)
	return append(dst, bytes.TrimSuffix(buf.Bytes(), []byte("\n"))...)
}
