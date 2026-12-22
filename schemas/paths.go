package schemas

import (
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

// formatSteps writes a handle's path, such as items[].name.
func formatSteps(steps []step) string {
	parts := make([]string, len(steps))
	for index, s := range steps {
		parts[index] = s.part()
	}
	return strings.ReplaceAll(strings.Join(parts, "."), ".[]", "[]")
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

// formatPath writes a concrete path with dots, such as items.0.name.
func formatPath(path []any) string {
	switch len(path) {
	case 0:
		return ""
	case 1:
		return partText(path[0])
	}
	var out strings.Builder
	for index, part := range path {
		if index > 0 {
			out.WriteByte('.')
		}
		out.WriteString(partText(part))
	}
	return out.String()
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
