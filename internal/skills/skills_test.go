package skills

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"reflect"
	"strings"
	"testing"
)

const md = "---\nname: cost-review\ndescription: Reviews spend.\nallowed-tools: usage.read models.list\nmetadata:\n  version: \"1\"\n---\n# Steps\r\nLook at usage.\n"

func archive(t *testing.T, entries map[string]string, mode fs.FileMode) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o644)
		if name != SkillFile && name != "cost-review/SKILL.md" {
			h.SetMode(mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImportExportRoundTrip(t *testing.T) {
	in := archive(t, map[string]string{
		"cost-review/SKILL.md": md, "cost-review/scripts/run.sh": "#!/bin/sh\necho hi\n",
		"cost-review/assets/logo.bin": "\x00\x01\xff", "__MACOSX/x": "junk",
	}, 0o755)
	files, m, err := ReadZip(in)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "cost-review" || !reflect.DeepEqual(m.AllowedTools, []string{"usage.read", "models.list"}) || !strings.HasPrefix(m.Body, "# Steps") || len(files) != 3 {
		t.Fatalf("manifest %+v, %d files", m, len(files))
	}
	out, err := WriteZip(m.Name, files)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := ReadZip(out)
	if err != nil || !reflect.DeepEqual(again, files) {
		t.Fatalf("round trip: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	big := strings.Repeat("a", MaxFile+1)
	many := map[string]string{SkillFile: md}
	for i := range MaxFiles {
		many["f"+strings.Repeat("x", i+1)] = ""
	}
	half := strings.Repeat("a", MaxFile)
	cases := map[string][]byte{
		"parent path":     archive(t, map[string]string{SkillFile: md, "../evil": "x"}, 0o644),
		"inner parent":    archive(t, map[string]string{SkillFile: md, "a/../../evil": "x"}, 0o644),
		"absolute":        archive(t, map[string]string{SkillFile: md, "/etc/passwd": "x"}, 0o644),
		"backslash":       archive(t, map[string]string{SkillFile: md, `..\evil`: "x"}, 0o644),
		"drive":           archive(t, map[string]string{SkillFile: md, "c:evil": "x"}, 0o644),
		"symlink":         archive(t, map[string]string{SkillFile: md, "link": "/etc/passwd"}, fs.ModeSymlink|0o777),
		"case clash":      archive(t, map[string]string{SkillFile: md, "skill.md": "x"}, 0o644),
		"file and folder": archive(t, map[string]string{SkillFile: md, "a": "x", "a/b": "y"}, 0o644),
		"big file":        archive(t, map[string]string{SkillFile: md, "big": big}, 0o644),
		"big in total":    archive(t, map[string]string{SkillFile: md, "1": half, "2": half, "3": half, "4": half}, 0o644),
		"too many":        archive(t, many, 0o644),
		"big archive":     make([]byte, MaxArchive+1),
		"not a zip":       []byte("hello"),
		"no SKILL.md":     archive(t, map[string]string{"cost-review/readme": "x"}, 0o644),
		"two folders":     archive(t, map[string]string{"cost-review/SKILL.md": md, "other/x": "x"}, 0o644),
		"wrong folder":    archive(t, map[string]string{"other/SKILL.md": md}, 0o644),
		"bad name":        archive(t, map[string]string{SkillFile: "---\nname: Bad--Name\ndescription: d\n---\n"}, 0o644),
		"no description":  archive(t, map[string]string{SkillFile: "---\nname: ok\n---\n"}, 0o644),
		"no frontmatter":  archive(t, map[string]string{SkillFile: "# hi"}, 0o644),
	}
	for what, data := range cases {
		if _, _, err := ReadZip(data); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
}
