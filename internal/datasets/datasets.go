// Package datasets reads and checks benchmark dataset rows (WI-76). Errors name
// the row and the reason and never quote a row's text.
package datasets

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits of one dataset version.
const (
	MaxRows  = 1000
	MaxBytes = 1 << 20  // all prompts and expected answers together
	MaxField = 32 << 10 // one prompt or expected answer
)

// Input formats.
const (
	FormatCSV   = "csv"
	FormatJSONL = "jsonl"
)

// Row is one case: a prompt and, optionally, the answer a person expects.
type Row struct {
	Prompt   string `json:"prompt"`
	Expected string `json:"expected,omitempty"`
}

// Error says why input was refused. Row is 1-based (the CSV header is not
// counted; a JSONL row is its line); 0 means the input as a whole.
type Error struct {
	Row    int
	Reason string
}

func (e *Error) Error() string {
	if e.Row == 0 {
		return e.Reason
	}
	return fmt.Sprintf("row %d: %s", e.Row, e.Reason)
}

func bad(row int, reason string) error { return &Error{Row: row, Reason: reason} }

// checker applies the limits row by row.
type checker struct {
	rows  []Row
	bytes int
}

func (c *checker) add(n int, r Row) error {
	switch {
	case strings.TrimSpace(r.Prompt) == "":
		return bad(n, "prompt is empty")
	case len(r.Prompt) > MaxField:
		return bad(n, "prompt is over 32 KiB")
	case len(r.Expected) > MaxField:
		return bad(n, "expected is over 32 KiB")
	case !utf8.ValidString(r.Prompt) || !utf8.ValidString(r.Expected):
		return bad(n, "text is not valid UTF-8")
	case strings.ContainsRune(r.Prompt, 0) || strings.ContainsRune(r.Expected, 0):
		return bad(n, "text holds a NUL byte")
	case len(c.rows) == MaxRows:
		return bad(n, "a dataset holds at most 1,000 rows")
	}
	if c.bytes += len(r.Prompt) + len(r.Expected); c.bytes > MaxBytes {
		return bad(n, "a dataset holds at most 1 MiB of text")
	}
	c.rows = append(c.rows, r)
	return nil
}

func (c *checker) result() ([]Row, int, error) {
	if len(c.rows) == 0 {
		return nil, 0, bad(0, "there are no rows")
	}
	return c.rows, c.bytes, nil
}

// Check applies the limits to rows typed by hand. It returns them with their
// total size in bytes.
func Check(rows []Row) ([]Row, int, error) {
	var c checker
	for i, r := range rows {
		if err := c.add(i+1, r); err != nil {
			return nil, 0, err
		}
	}
	return c.result()
}

// Parse reads a CSV or JSONL file.
func Parse(format, content string) ([]Row, int, error) {
	content = strings.TrimPrefix(content, "\ufeff")
	if !utf8.ValidString(content) {
		return nil, 0, bad(0, "the file is not valid UTF-8")
	}
	switch format {
	case FormatCSV:
		return parseCSV(content)
	case FormatJSONL:
		return parseJSONL(content)
	}
	return nil, 0, bad(0, "format must be csv or jsonl")
}

func parseCSV(content string) ([]Row, int, error) {
	r := csv.NewReader(strings.NewReader(content))
	header, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil, 0, bad(0, "the file is empty")
	}
	if err != nil {
		return nil, 0, bad(0, "the header line is not valid CSV")
	}
	for i := range header {
		header[i] = strings.ToLower(strings.TrimSpace(header[i]))
	}
	prompt, expected := slices.Index(header, "prompt"), slices.Index(header, "expected")
	want := 1
	if expected >= 0 {
		want = 2
	}
	if prompt < 0 || len(header) != want {
		return nil, 0, bad(0, "the header must be prompt, with an optional expected column")
	}
	var c checker
	for n := 1; ; n++ {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, csv.ErrFieldCount) {
			return nil, 0, bad(n, "the number of columns differs from the header")
		}
		if err != nil {
			return nil, 0, bad(n, "not valid CSV (check the quotes)")
		}
		row := Row{Prompt: record[prompt]}
		if expected >= 0 {
			row.Expected = record[expected]
		}
		if err := c.add(n, row); err != nil {
			return nil, 0, err
		}
	}
	return c.result()
}

func parseJSONL(content string) ([]Row, int, error) {
	var c checker
	n := 0
	for line := range strings.SplitSeq(content, "\n") {
		n++
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row Row
		dec := json.NewDecoder(bytes.NewReader([]byte(line)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			return nil, 0, bad(n, `not a JSON object with the text fields "prompt" and "expected" only`)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, 0, bad(n, "more than one value on the line")
		}
		if err := c.add(n, row); err != nil {
			return nil, 0, err
		}
	}
	return c.result()
}
