package hook

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A projectRule is one of the project's .agents/rules files: the globs its paths frontmatter
// names, relative to the project root, and the text the model reads.
type projectRule struct {
	name  string
	globs []*regexp.Regexp
	body  string
}

// loadRules is the text of the rules whose paths the call touches that the session has not read
// yet, which it then records; a session that resumed after compaction reads them again.
func loadRules(request Request, call Call) (string, error) {
	if !filepath.IsAbs(request.State) {
		return "", errors.New("no state directory holds the session's record")
	}
	record := filepath.Join(request.State, "hooks", sessionRecord(request.Harness, call.Session))
	if call.Compacted {
		if err := os.Remove(record); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return "", nil
	}
	touched := relative(request.Root, call.Cwd, append(slices.Clone(call.Paths), readsOneFile(call.Command)...))
	if len(touched) == 0 {
		return "", nil
	}
	project, err := readRules(filepath.Join(request.Root, ".agents", "rules"))
	if err != nil || len(project) == 0 {
		return "", err
	}
	var loaded []string
	if data, err := os.ReadFile(record); err == nil {
		if err := json.Unmarshal(data, &loaded); err != nil {
			loaded = nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	var text strings.Builder
	for _, rule := range project {
		if slices.Contains(loaded, rule.name) || !rule.matchesAny(touched) {
			continue
		}
		loaded = append(loaded, rule.name)
		fmt.Fprintf(&text, "The project's rule %s, for the files this call touches:\n\n%s\n\n", rule.name, strings.TrimSpace(rule.body))
	}
	if text.Len() == 0 {
		return "", nil
	}
	if err := writeRecord(record, loaded); err != nil {
		return "", err
	}
	return strings.TrimSpace(text.String()), nil
}

func sessionRecord(harness, session string) string {
	sum := sha256.Sum256([]byte(session))
	return harness + "-" + hex.EncodeToString(sum[:8]) + ".json"
}

func writeRecord(record string, loaded []string) error {
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(loaded)
	if err != nil {
		return err
	}
	temporary := record + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, record)
}

func (r projectRule) matchesAny(files []string) bool {
	for _, file := range files {
		for _, glob := range r.globs {
			if glob.MatchString(file) {
				return true
			}
		}
	}
	return false
}

// relative gives each file as a slash path under root, resolving a relative one against cwd
// (or root); a file outside root has no project rule.
func relative(root, cwd string, files []string) []string {
	if cwd == "" {
		cwd = root
	}
	var out []string
	for _, file := range files {
		if !filepath.IsAbs(file) {
			file = filepath.Join(cwd, file)
		}
		rel, err := filepath.Rel(root, filepath.Clean(file))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

// readRules reads each rule file's paths frontmatter, a YAML list or one comma string.
func readRules(directory string) ([]projectRule, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []projectRule
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, err
		}
		globs, body := frontmatterPaths(string(data))
		rule := projectRule{name: strings.TrimSuffix(entry.Name(), ".md"), body: body}
		for _, glob := range globs {
			rule.globs = append(rule.globs, globPattern(glob))
		}
		if len(rule.globs) > 0 {
			out = append(out, rule)
		}
	}
	return out, nil
}

func frontmatterPaths(text string) ([]string, string) {
	if !strings.HasPrefix(text, "---\n") {
		return nil, text
	}
	head, body, found := strings.Cut(text[4:], "\n---\n")
	if !found {
		return nil, text
	}
	var globs []string
	listing := false
	scanner := bufio.NewScanner(strings.NewReader(head))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "paths:"):
			value := strings.TrimSpace(strings.TrimPrefix(line, "paths:"))
			listing = value == ""
			for item := range strings.SplitSeq(unquote(value), ",") {
				if item = strings.TrimSpace(item); item != "" {
					globs = append(globs, item)
				}
			}
		case listing && strings.HasPrefix(strings.TrimSpace(line), "- "):
			globs = append(globs, unquote(strings.TrimSpace(strings.TrimSpace(line)[2:])))
		default:
			listing = false
		}
	}
	return globs, body
}

func unquote(value string) string {
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		return value[1 : len(value)-1]
	}
	return value
}

// globPattern matches a slash path against a rule glob: ** spans directories, * and ? stay
// within one, {a,b} is either.
func globPattern(glob string) *regexp.Regexp {
	var pattern strings.Builder
	pattern.WriteString("^")
	braces := 0
	for index := 0; index < len(glob); index++ {
		switch character := glob[index]; {
		case strings.HasPrefix(glob[index:], "**/"):
			pattern.WriteString("(?:.*/)?")
			index += 2
		case strings.HasPrefix(glob[index:], "**"):
			pattern.WriteString(".*")
			index++
		case character == '*':
			pattern.WriteString("[^/]*")
		case character == '?':
			pattern.WriteString("[^/]")
		case character == '{':
			pattern.WriteString("(?:")
			braces++
		case character == '}' && braces > 0:
			pattern.WriteString(")")
			braces--
		case character == ',' && braces > 0:
			pattern.WriteString("|")
		default:
			pattern.WriteString(regexp.QuoteMeta(string(character)))
		}
	}
	pattern.WriteString("$")
	return regexp.MustCompile(pattern.String())
}

// readsOneFile is the file a shell command reads when it is one read of one file, as Claude
// Code counts one: cat, nl, head, tail, sed -n, grep or rg with a single file operand and no
// pipe or chained command.
func readsOneFile(command string) []string {
	words, ok := shellWords(command)
	if !ok || len(words) < 2 {
		return nil
	}
	reader, known := readers[path.Base(words[0])]
	if !known {
		return nil
	}
	var operands []string
	given := false
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		case word == "--":
			operands = append(operands, words[index+1:]...)
			index = len(words)
		case strings.HasPrefix(word, "-") && len(word) > 1:
			if slices.Contains(reader.valued, word) {
				given = given || word == "-e" || word == "-f"
				index++
			}
		default:
			operands = append(operands, word)
		}
	}
	// sed's script and grep's pattern come first unless an option gave them.
	if reader.script && !given && len(operands) > 0 {
		operands = operands[1:]
	}
	if len(operands) != 1 {
		return nil
	}
	return operands
}

// A reader is a command that reads files: its options that take a value, and whether a script
// or a pattern operand precedes the files.
type reader struct {
	valued []string
	script bool
}

var (
	searcher = reader{valued: []string{"-e", "-f", "-A", "-B", "-C", "-m", "-g", "-t"}, script: true}
	readers  = map[string]reader{
		"cat": {}, "nl": {},
		"head": {valued: []string{"-n", "-c"}}, "tail": {valued: []string{"-n", "-c"}},
		"sed":  {valued: []string{"-e", "-f"}, script: true},
		"grep": searcher, "egrep": searcher, "fgrep": searcher, "rg": searcher,
	}
)

// shellWords splits a simple command into words, honouring quotes; false for anything a shell
// would do more with: pipes, chains, redirections, substitutions.
func shellWords(command string) ([]string, bool) {
	var words []string
	var word strings.Builder
	inWord := false
	for index := 0; index < len(command); index++ {
		character := command[index]
		switch {
		case character == '\'':
			end := strings.IndexByte(command[index+1:], '\'')
			if end < 0 {
				return nil, false
			}
			word.WriteString(command[index+1 : index+1+end])
			index += end + 1
			inWord = true
		case character == '"':
			end := strings.IndexByte(command[index+1:], '"')
			if end < 0 || strings.ContainsAny(command[index+1:index+1+end], "$`\\") {
				return nil, false
			}
			word.WriteString(command[index+1 : index+1+end])
			index += end + 1
			inWord = true
		case character == ' ' || character == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case strings.IndexByte("|;&<>()$`\\\n", character) >= 0:
			return nil, false
		default:
			word.WriteByte(character)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, true
}
