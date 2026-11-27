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

func indexStep(text string) (step, bool) {
	if !indexPattern.MatchString(text) {
		return step{}, false
	}
	index, _ := strconv.Atoi(text)
	return step{kind: stepIndex, index: index}, true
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
		if text == "*" {
			steps = append(steps, step{kind: stepValues})
		} else if index, ok := indexStep(text); ok {
			steps = append(steps, index)
		} else {
			steps = append(steps, step{kind: stepKey, key: text})
		}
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
			} else if inside == "*" {
				steps = append(steps, step{kind: stepValues})
			} else if parsed, ok := indexStep(inside); ok {
				steps = append(steps, parsed)
			} else {
				steps = append(steps, step{kind: stepKey, key: strings.Trim(inside, `"'`)})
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

func appendStrings(path []string, part ...string) []string {
	next := make([]string, len(path), len(path)+len(part))
	copy(next, path)
	return append(next, part...)
}
