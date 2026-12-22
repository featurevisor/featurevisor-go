package schemas

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type stepKind int

const (
	stepKey stepKind = iota
	stepIndex
	stepItems
	stepValues
)

// step is one step of a field path: an object key, an array index, every item, or every value of an open object.
type step struct {
	kind  stepKind
	key   string
	index int
}

func (s step) part() string {
	switch s.kind {
	case stepKey:
		return s.key
	case stepIndex:
		return strconv.Itoa(s.index)
	case stepItems:
		return "[]"
	}
	return "*"
}

// maxPathSteps is the most steps of a path a form name or a field can place a value by, twice what a
// value can nest through references, so a path a request makes up costs nothing.
const maxPathSteps = 256

var indexPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)

// readsAsKey reports whether parsePath reads a key as that one key, so 2fa does and 2, * and a.b do not.
func readsAsKey(key string) bool {
	return key != "" && key != "*" && !indexPattern.MatchString(key) && !strings.ContainsAny(key, ".[]")
}

// stepOf reads a step's text as *, an index or a key, named name, which differs from the text when a bracket's quotes go.
func stepOf(text string, name string) step {
	if text == "*" {
		return step{kind: stepValues}
	}
	if indexPattern.MatchString(text) {
		index, _ := strconv.Atoi(text)
		return step{kind: stepIndex, index: index}
	}
	return step{kind: stepKey, key: name}
}

// parsePath reads a field path as form libraries write it: address.city,
// items.0.name, items[0].name, items[].name or labels.*. A number after a dot
// or in brackets is an index, so items.0 and items[0] are the same.
func parsePath(path string) []step {
	steps := []step{}
	var key strings.Builder
	flush := func() {
		if key.Len() == 0 {
			return
		}
		text := key.String()
		key.Reset()
		steps = append(steps, stepOf(text, text))
	}
	for index := 0; index < len(path); {
		character := path[index]
		switch character {
		case '.':
			flush()
			index++
		case '[':
			flush()
			if index+1 < len(path) && (path[index+1] == '"' || path[index+1] == '\'') {
				if quoted, closes, ok := readQuoted(path, index+1); ok {
					steps = append(steps, step{kind: stepKey, key: quoted})
					index = closes + 1
					continue
				}
			}
			end := strings.IndexByte(path[index:], ']')
			var inside string
			if end == -1 {
				inside = path[index+1:]
				index = len(path)
			} else {
				inside = path[index+1 : index+end]
				index += end + 1
			}
			if inside == "" {
				steps = append(steps, step{kind: stepItems})
			} else {
				// The step is read before the quotes go, so ["0"] is the key 0.
				steps = append(steps, stepOf(inside, trimQuotes(inside)))
			}
		default:
			key.WriteByte(character)
			index++
		}
	}
	flush()
	return steps
}

// quotedKey writes a key in brackets, quoted as JSON quotes text in every SDK. encoding/json is not used,
// since it also escapes &, <, > and the line separators, so a key would be written as no other SDK writes it.
func quotedKey(key string) string {
	var out strings.Builder
	out.WriteString(`["`)
	for _, character := range key {
		switch character {
		case '"', '\\':
			out.WriteByte('\\')
			out.WriteRune(character)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if character < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, character)
			} else {
				out.WriteRune(character)
			}
		}
	}
	out.WriteString(`"]`)
	return out.String()
}

// joinKey gives a path with a key after it: by a dot, or quoted in brackets where a path would read the key otherwise.
func joinKey(at string, key string) string {
	if !readsAsKey(key) {
		return at + quotedKey(key)
	}
	if at == "" {
		return key
	}
	return at + "." + key
}

// joinPaths gives two paths as one, the second written from where the first ends, which may start with a bracket.
func joinPaths(at string, path string) string {
	if at == "" || path == "" {
		return at + path
	}
	if path[0] == '[' {
		return at + path
	}
	return at + "." + path
}

// formatSteps writes a handle's path, the one writer of paths: keys by dots, each quoted in brackets
// where a path would read it otherwise, such as labels["member.joined"], indexes by dots, [] for every
// item and * for every value.
func formatSteps(steps []step) string {
	text := ""
	for _, s := range steps {
		switch s.kind {
		case stepKey:
			text = joinKey(text, s.key)
		case stepIndex:
			if text == "" {
				text = strconv.Itoa(s.index)
			} else {
				text += "." + strconv.Itoa(s.index)
			}
		case stepItems:
			text += "[]"
		default:
			text = joinPaths(text, "*")
		}
	}
	return text
}

// readQuoted reads a key quoted in brackets, from the quote at start, and gives it with where the
// bracket after it closes, or false where no bracket follows the closing quote. A backslash escapes
// the next character, and double quotes read as JSON reads them.
func readQuoted(path string, start int) (string, int, bool) {
	quote := path[start]
	for index := start + 1; index < len(path); index++ {
		character := path[index]
		if character == '\\' {
			index++
			continue
		}
		if character != quote {
			continue
		}
		if index+1 >= len(path) || path[index+1] != ']' {
			return "", 0, false
		}
		inside := path[start+1 : index]
		key := unescapeQuoted(inside)
		if quote == '"' {
			var decoded string
			if json.Unmarshal([]byte(`"`+inside+`"`), &decoded) == nil {
				key = decoded
			}
		}
		return key, index + 1, true
	}
	return "", 0, false
}

// unescapeQuoted gives an escape JSON does not know as the character after its backslash.
func unescapeQuoted(inside string) string {
	var out strings.Builder
	for index := 0; index < len(inside); index++ {
		if inside[index] == '\\' && index+1 < len(inside) {
			index++
		}
		out.WriteByte(inside[index])
	}
	return out.String()
}

// messagePath gives a field's message path: keys, [] for items and * for an open object's values.
func messagePath(field string) []string {
	mpath := []string{}
	for _, s := range parsePath(field) {
		switch s.kind {
		case stepKey:
			mpath = append(mpath, s.key)
		case stepValues:
			mpath = append(mpath, "*")
		default:
			mpath = append(mpath, "[]")
		}
	}
	return mpath
}

func partText(part any) string { return fmt.Sprint(part) }

// formatPath writes a concrete path with dots, such as items.0.name: indexes by dots, and keys as formatSteps writes them.
func formatPath(path []any) string {
	if len(path) == 1 {
		if key, isText := path[0].(string); isText && readsAsKey(key) {
			return key
		}
	}
	text := ""
	for _, part := range path {
		if key, isText := part.(string); isText {
			text = joinKey(text, key)
		} else if text == "" {
			text = partText(part)
		} else {
			text += "." + partText(part)
		}
	}
	return text
}

// isAtOrInside reports whether inner is outer or a path inside it.
func isAtOrInside(inner []any, outer []any) bool {
	if len(inner) < len(outer) {
		return false
	}
	for index := range outer {
		if partText(inner[index]) != partText(outer[index]) {
			return false
		}
	}
	return true
}

// pathTree holds paths by their steps, which says whether any of them sits at or inside a place
// without looking at each, since a long list can have as many issues as it has places to ask about.
type pathTree struct {
	root pathPart
	any  bool
}

type pathPart struct{ inside map[string]*pathPart }

func (t *pathTree) add(path []any) {
	part := &t.root
	t.any = true
	for _, step := range path {
		key := partText(step)
		next := part.inside[key]
		if next == nil {
			next = &pathPart{}
			if part.inside == nil {
				part.inside = map[string]*pathPart{}
			}
			part.inside[key] = next
		}
		part = next
	}
}

// reaches reports whether a path added is this one, or one inside it.
func (t *pathTree) reaches(path []any) bool {
	part := &t.root
	for index := 0; part != nil && index < len(path); index++ {
		part = part.inside[partText(path[index])]
	}
	return t.any && part != nil
}

// matchesSteps reports whether a concrete path matches a path with [] and * steps, at or inside it.
func matchesSteps(path []any, steps []step) bool {
	if len(path) < len(steps) {
		return false
	}
	for index, s := range steps {
		part := partText(path[index])
		if s.kind == stepIndex && part != strconv.Itoa(s.index) {
			return false
		}
		if s.kind == stepKey && part != s.key {
			return false
		}
	}
	return true
}

// sameStep reports whether two steps are the same: the same key, the same index, or [] with [].
func sameStep(s step, other step) bool {
	return s.kind == other.kind && (s.kind != stepKey || s.key == other.key) && (s.kind != stepIndex || s.index == other.index)
}

// startsWith reports whether steps start with the given ones, each the same.
func startsWith(steps []step, start []step) bool {
	if len(steps) < len(start) {
		return false
	}
	for index, s := range start {
		if !sameStep(s, steps[index]) {
			return false
		}
	}
	return true
}

// stepsOf gives the steps of a concrete path, for finding the field it names in a schema.
func stepsOf(path []any) []step {
	steps := make([]step, len(path))
	for index, part := range path {
		if number, ok := part.(int); ok {
			steps[index] = step{kind: stepIndex, index: number}
		} else {
			steps[index] = step{kind: stepKey, key: partText(part)}
		}
	}
	return steps
}

func appendPath(path []any, part any) []any {
	next := make([]any, len(path), len(path)+1)
	copy(next, path)
	return append(next, part)
}

// pushPath gives a path with one more part, written after the path where it has room, which the walk
// that calls it relies on: what it passes down is read only while the call lasts, and a sibling writes
// over it after. A path to keep is made with appendPath.
func pushPath(path []any, part any) []any { return append(path, part) }

// pushStrings is pushPath for a message path.
func pushStrings(path []string, part string) []string { return append(path, part) }

func appendStrings(path []string, part ...string) []string {
	next := make([]string, len(path), len(path)+len(part))
	copy(next, path)
	return append(next, part...)
}

// trimQuotes takes one quote off each end, as a bracket's quotes are written.
func trimQuotes(text string) string {
	if text != "" && (text[0] == '"' || text[0] == '\'') {
		text = text[1:]
	}
	if text != "" && (text[len(text)-1] == '"' || text[len(text)-1] == '\'') {
		text = text[:len(text)-1]
	}
	return text
}
