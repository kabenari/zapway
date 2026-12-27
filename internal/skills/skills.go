// Package skills reads and writes skills in the open Agent Skills format
// (agentskills.io/specification): a folder with SKILL.md, YAML frontmatter and
// Markdown, plus any other files.
//
// A skill is untrusted data. Nothing here runs, renders or follows any of it;
// archives are read into memory under fixed size limits and every path is
// checked.
package skills

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Limits of one skill.
const (
	MaxArchive   = 2 << 20 // bytes of the zip
	MaxTotal     = 4 << 20 // bytes of all files
	MaxFile      = 1 << 20
	MaxFiles     = 100
	maxPath      = 255
	maxDepth     = 8
	maxFrontYAML = 16 << 10
)

// SkillFile is the file every skill has.
const SkillFile = "SKILL.md"

// ErrInvalid marks a skill or archive that is refused; its text says why.
var ErrInvalid = errors.New("invalid skill")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// File is one file of a skill folder, by its path inside the folder.
type File struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
	// Executable is kept only so an export has the same file modes.
	Executable bool `json:"executable,omitempty"`
}

// IsScript reports a file the gateway keeps and never runs.
func IsScript(p string) bool { return strings.HasPrefix(p, "scripts/") }

// Manifest is what the gateway reads out of SKILL.md.
type Manifest struct {
	Name, Description string
	AllowedTools      []string
	// Body is the instructions after the frontmatter.
	Body string
}

var nameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Parse validates a SKILL.md and returns what it says.
func Parse(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > MaxFile || !utf8.Valid(data) {
		return m, invalid("SKILL.md must be UTF-8 text of at most 1 MiB")
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return m, invalid("SKILL.md must start with YAML frontmatter between --- lines")
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		front, ok = strings.CutSuffix(rest, "\n---")
	}
	if !ok || len(front) > maxFrontYAML {
		return m, invalid("SKILL.md frontmatter is not closed by --- or is longer than 16 KiB")
	}
	var y struct {
		Name          string            `yaml:"name"`
		Description   string            `yaml:"description"`
		License       string            `yaml:"license"`
		Compatibility string            `yaml:"compatibility"`
		Metadata      map[string]string `yaml:"metadata"`
		AllowedTools  string            `yaml:"allowed-tools"`
	}
	if err := yaml.Unmarshal([]byte(front), &y); err != nil {
		return m, invalid("SKILL.md frontmatter is not valid YAML")
	}
	switch {
	case len(y.Name) > 64 || !nameRE.MatchString(y.Name):
		return m, invalid("name must be 1-64 of a-z, 0-9 and single hyphens, not at either end")
	case strings.TrimSpace(y.Description) == "" || utf8.RuneCountInString(y.Description) > 1024:
		return m, invalid("description must be 1-1024 characters")
	case utf8.RuneCountInString(y.Compatibility) > 500:
		return m, invalid("compatibility must be at most 500 characters")
	}
	return Manifest{Name: y.Name, Description: y.Description, AllowedTools: strings.Fields(y.AllowedTools), Body: body}, nil
}

func checkPath(p string) error {
	switch {
	case p == "" || len(p) > maxPath || !utf8.ValidString(p):
		return invalid("a file path is empty, too long or not UTF-8")
	case !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, `\:`) || strings.ContainsFunc(p, unicode.IsControl):
		return invalid("file path %q leaves the skill folder or holds characters that are not allowed", p)
	case strings.Count(p, "/") >= maxDepth:
		return invalid("file path %q is too deep", p)
	}
	return nil
}

// Check validates a whole skill folder and returns its manifest.
func Check(files []File) (Manifest, error) {
	if len(files) > MaxFiles {
		return Manifest{}, invalid("a skill holds at most %d files", MaxFiles)
	}
	total := 0
	seen, dirs := map[string]bool{}, map[string]bool{}
	var md []byte
	for _, f := range files {
		if err := checkPath(f.Path); err != nil {
			return Manifest{}, err
		}
		if len(f.Data) > MaxFile {
			return Manifest{}, invalid("file %q is larger than 1 MiB", f.Path)
		}
		if total += len(f.Data); total > MaxTotal {
			return Manifest{}, invalid("the files are larger than 4 MiB together")
		}
		// Compared without case: some file systems would merge the two.
		low := strings.ToLower(f.Path)
		if seen[low] {
			return Manifest{}, invalid("file %q appears twice", f.Path)
		}
		seen[low] = true
		for d := path.Dir(low); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
		if f.Path == SkillFile {
			md = f.Data
		}
	}
	for p := range seen {
		if dirs[p] {
			return Manifest{}, invalid("%q is both a file and a folder", p)
		}
	}
	if md == nil {
		return Manifest{}, invalid("the skill has no SKILL.md")
	}
	return Parse(md)
}

// ReadZip reads a skill archive: SKILL.md at the top, or one folder named as
// the skill that holds everything. macOS resource entries are skipped.
func ReadZip(data []byte) ([]File, Manifest, error) {
	var none Manifest
	if len(data) > MaxArchive {
		return nil, none, invalid("the archive is larger than 2 MiB")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	// ErrInsecurePath still returns a reader; checkPath refuses such names.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, none, invalid("the archive is not a zip file")
	}
	var files []File
	total := 0
	for _, e := range zr.File {
		if strings.HasPrefix(e.Name, "__MACOSX/") || path.Base(e.Name) == ".DS_Store" {
			continue
		}
		if name, dir := strings.CutSuffix(e.Name, "/"); dir {
			if err := checkPath(name); err != nil {
				return nil, none, err
			}
			continue
		}
		if err := checkPath(e.Name); err != nil {
			return nil, none, err
		}
		if !e.Mode().IsRegular() {
			return nil, none, invalid("%q is a link or a special file", e.Name)
		}
		if len(files) >= MaxFiles {
			return nil, none, invalid("a skill holds at most %d files", MaxFiles)
		}
		r, err := e.Open()
		if err != nil {
			return nil, none, invalid("%q cannot be read", e.Name)
		}
		// The sizes in the archive are not trusted: what is read is bounded.
		b, err := io.ReadAll(io.LimitReader(r, MaxFile+1))
		_ = r.Close()
		if err != nil {
			return nil, none, invalid("%q cannot be read", e.Name)
		}
		if total += len(b); len(b) > MaxFile || total > MaxTotal {
			return nil, none, invalid("the files are too large once unpacked")
		}
		files = append(files, File{Path: e.Name, Data: b, Executable: e.Mode()&0o111 != 0})
	}
	root := ""
	if !slices.ContainsFunc(files, func(f File) bool { return f.Path == SkillFile }) && len(files) > 0 {
		root, _, _ = strings.Cut(files[0].Path, "/")
		for i := range files {
			rest, ok := strings.CutPrefix(files[i].Path, root+"/")
			if !ok {
				return nil, none, invalid("the archive must hold SKILL.md at its top or in one folder")
			}
			files[i].Path = rest
		}
	}
	m, err := Check(files)
	if err != nil {
		return nil, none, err
	}
	if root != "" && root != m.Name {
		return nil, none, invalid("the folder is %q but the skill is named %q", root, m.Name)
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, m, nil
}

// WriteZip writes the folder name/ holding the files, byte for byte.
func WriteZip(name string, files []File) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		h := &zip.FileHeader{Name: name + "/" + f.Path, Method: zip.Deflate}
		mode := fs.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
