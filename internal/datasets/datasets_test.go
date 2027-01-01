package datasets

import (
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	good := map[string]string{
		FormatCSV:   "\ufeffexpected,Prompt\nfour,\"what is\n2+2\"\n,hi\n",
		FormatJSONL: "{\"prompt\":\"what is\\n2+2\",\"expected\":\"four\"}\n\n{\"prompt\":\"hi\"}\n",
	}
	for format, content := range good {
		rows, n, err := Parse(format, content)
		if err != nil || len(rows) != 2 || rows[0].Expected != "four" || rows[1].Prompt != "hi" || n != len("what is\n2+2fourhi") {
			t.Errorf("%s = %+v %d %v", format, rows, n, err)
		}
	}
	big := strings.Repeat("x", MaxField+1)
	for _, tc := range []struct {
		name, format, content, want string
	}{
		{"empty file", FormatCSV, "", "the file is empty"},
		{"no prompt column", FormatCSV, "question\nx\n", "the header must be prompt"},
		{"extra column", FormatCSV, "prompt,secretcolumn\nx,y\n", "the header must be prompt"},
		{"column count", FormatCSV, "prompt,expected\na,b\nSECRET\n", "row 2: the number of columns"},
		{"bad quote", FormatCSV, "prompt\nok\n\"SECRET\n", "row 2: not valid CSV"},
		{"empty prompt", FormatCSV, "prompt,expected\na,b\n ,c\n", "row 2: prompt is empty"},
		{"long field", FormatCSV, "prompt\n" + big + "\n", "row 1: prompt is over 32 KiB"},
		{"not json", FormatJSONL, "{\"prompt\":\"a\"}\nSECRET\n", "row 2: not a JSON object"},
		{"unknown field", FormatJSONL, `{"prompt":"a","SECRET":1}`, "row 1: not a JSON object"},
		{"two values", FormatJSONL, `{"prompt":"a"} {"prompt":"b"}`, "row 1: more than one value"},
		{"too many rows", FormatJSONL, strings.Repeat("{\"prompt\":\"a\"}\n", MaxRows+1), "row 1001: a dataset holds at most 1,000 rows"},
		{"too much text", FormatJSONL, strings.Repeat("{\"prompt\":\""+strings.Repeat("a", MaxField)+"\"}\n", 33), "row 33: a dataset holds at most 1 MiB"},
		{"no rows", FormatCSV, "prompt\n", "there are no rows"},
		{"format", "xlsx", "a", "format must be csv or jsonl"},
		{"encoding", FormatCSV, "prompt\n\xff\n", "not valid UTF-8"},
	} {
		_, _, err := Parse(tc.format, tc.content)
		var e *Error
		if !errors.As(err, &e) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, _, err := Check([]Row{{Prompt: "a"}, {Prompt: ""}}); err == nil || err.Error() != "row 2: prompt is empty" {
		t.Errorf("Check = %v", err)
	}
}
