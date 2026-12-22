package schemas

import (
	"math"
	"slices"
	"strings"
)

// isSpace reports whether a character is white space as JavaScript reads it, the set \s matches,
// which Go's own unicode.IsSpace differs from: it takes U+0085 and leaves out U+FEFF.
func isSpace(character rune) bool {
	switch {
	case character >= 0x09 && character <= 0x0D, character == 0x20, character == 0xA0, character == 0x1680,
		character >= 0x2000 && character <= 0x200A, character == 0x2028, character == 0x2029,
		character == 0x202F, character == 0x205F, character == 0x3000, character == 0xFEFF:
		return true
	}
	return false
}

// trimmed gives text without the white space around it.
func trimmed(text string) string { return strings.TrimFunc(text, isSpace) }

// isBlank reports whether a value says nothing was entered: null, NaN, or text that is empty or all white space.
func isBlank(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return trimmed(v) == ""
	}
	n, isNumber := number(value)
	return isNumber && math.IsNaN(n)
}

// isExcluded reports whether a node is left out of its object, whatever its value is.
func isExcluded(object any) bool { return child(object, "excluded") == true }

// holdsObject reports whether a field holds an object: its own, a schema's it references, or a nullable one's.
func holdsObject(field any, resolve resolver) bool {
	resolved := resolveNode(field, resolve)
	if resolved == nil {
		return false
	}
	return isObjectNode(resolved) || isObjectNode(nonNullBranch(resolved, resolve, nil))
}

// hasObjectField reports whether a node has a field that holds an object, which is absent when it is left with no values.
func hasObjectField(object node, resolve resolver) bool {
	for _, field := range asMap(object["properties"]) {
		if holdsObject(field, resolve) {
			return true
		}
	}
	return false
}

// isEmptyObject reports whether a value is an object with no values, as an optional object nobody filled in is once read.
func isEmptyObject(value any) bool {
	object, isObject := value.(map[string]any)
	return isObject && len(object) == 0
}

// notAskedFor gives, of an object's keys whose own object holds nothing, as a form's untouched group
// does, those that nothing asks for, which are not there. One that is asked for is there, and so can
// bring others in turn.
func notAskedFor(object node, value map[string]any, empty []string) []string {
	held := merged(value)
	for _, key := range empty {
		delete(held, key)
	}
	left := empty
	for {
		required := requiredKeys(object, held)
		rest := left[:0]
		for _, key := range left {
			if slices.ContainsFunc(required, func(need requiredKey) bool { return need.key == key }) {
				held[key] = value[key]
			} else {
				rest = append(rest, key)
			}
		}
		if len(rest) == 0 || len(rest) == len(left) {
			return rest
		}
		left = rest
	}
}

// readsDifferently reports whether a node's own keywords change how a value is read.
func readsDifferently(object node) bool {
	return has(object, "excluded") || object["blank"] == "absent" || object["trim"] == true
}

// readsInput reports whether a value is read otherwise than as given anywhere under a node, or can
// be once a mutation matches, so a schema that never does costs nothing more.
func readsInput(object any, resolve resolver) bool {
	var holds func(value any) bool
	holds = func(value any) bool {
		if list, isList := asList(value); isList {
			for _, item := range list {
				if holds(item) {
					return true
				}
			}
			return false
		}
		fields := asMap(value)
		if fields == nil {
			return false
		}
		if readsDifferently(fields) {
			return true
		}
		for _, field := range fields {
			if holds(field) {
				return true
			}
		}
		return false
	}
	return someNode(object, resolve, func(each node) bool {
		if readsDifferently(each) || hasObjectField(each, resolve) || variantsOf(each, resolve) != nil {
			return true
		}
		for _, write := range writesOf(each, resolve) {
			if holds(write.written.part) {
				return true
			}
		}
		return false
	})
}

// maxValueDepth is how deep a value is followed where the schema does not say how far it goes.
const maxValueDepth = 1024

// readKey names a value read for a schema node, so a value that nests through references is read once for each schema it meets.
type readKey struct {
	value  objectKey
	target uintptr
}

type readEntry struct {
	// value and target are kept so the addresses they are found by stay their own.
	value  any
	target node
	read   any
}

// takenKey names the oneOf a branch took a value under, by the oneOf and by the value: an object by
// identity, and any other value by what it is.
type takenKey struct {
	oneOf uintptr
	value any
}

type taken struct {
	oneOf  node
	value  any
	branch any
	read   any
}

// takenKeyOf names a value: a map or a list by where it lives, anything else by itself.
func takenKeyOf(value any) any {
	if key, isObject := objectKeyOf(value); isObject {
		return key
	}
	return value
}

// reading is how a schema whose fields can be excluded, blank or trimmed reads a value, before its
// rules see it. One belongs to one validation or one view.
type reading struct {
	adjust  adjustFunc
	resolve resolver
	known   map[readKey]readEntry
	taken   map[takenKey]taken
	// differs is whether any oneOf took a value as a branch read it otherwise than as given.
	differs  bool
	settling bool
	// keepExcluded keeps excluded fields, and those of variants the value is not, so what is left out is only
	// what holds no value, as a saved record is judged.
	keepExcluded bool
}

// newReading gives the reading of a validation or a view, with what applies a node's matching mutations.
func newReading(adjust adjustFunc, resolve resolver) *reading {
	return &reading{adjust: adjust, resolve: resolve, known: map[readKey]readEntry{}, taken: map[takenKey]taken{}}
}

// read gives a value as a node's rules see it, which reads a value as a schema's rules see it, and
// is also what a form sends:
//
//   - a field that is excluded is not there,
//   - a field whose node says blank: absent is not there when it holds null, NaN, or text that is
//     empty or all white space,
//   - text whose node says trim: true has no white space around it,
//   - a field of a variant that the value does not say it is is not there.
//
// Only a field can be absent, so the value itself and a list's items never are. What nothing
// changes is shared with the value given, which is never changed. Under a oneOf, a value is read as
// the one branch that takes its kind says, and is left as given where several take it, until judging
// it says which one did, for settled.
//
// A node's mutations match the value as it is read, and can change how it is read, so the two are
// settled together: each round reads the value given under the mutations that matched the round
// before, until the same ones match. Lint refuses a field whose exclusion depends on itself, which
// is all that could keep them from settling, and one round per mutation is then enough.
func (g *reading) read(object any, value any) any { return g.readAt(object, value, 0, 0) }

// readAt reads a value at a node. depth counts the references followed, and hops the steps taken
// since the walk last went into the value, which a schema that is a variant of itself would take
// without end, so past the same limit a value is left as it is.
func (g *reading) readAt(object any, value any, depth int, hops int) any {
	if value == nil || value == absent || hops > maxReferenceDepth {
		return value
	}
	// Text, a number or a boolean under a node with no reference, oneOf or mutations reads as given, or trimmed.
	switch v := value.(type) {
	case string, float64, bool:
		if rules := asMap(object); rules != nil && plainRules(rules) {
			if text, isText := v.(string); isText && rules["trim"] == true {
				return trimmed(text)
			}
			return value
		}
	}
	// It was read before it was judged, so the mutations that match it now are those that did.
	if g.settling {
		return g.under(g.adjust(object, value), value, depth, hops)
	}
	rounds := 0
	if list, isList := asList(child(object, "mutations")); isList {
		rounds = len(list)
	}
	rules := g.adjust(object, value)
	for round := 0; round < rounds; round++ {
		found := g.under(rules, value, depth, hops)
		if identical(found, value) {
			return found
		}
		next := g.adjust(object, found)
		if identical(next, rules) {
			return found
		}
		rules = next
	}
	return g.under(rules, value, depth, hops)
}

// plainRules reports whether a node has no reference, oneOf or mutations, so a primitive under it reads by its own keywords alone.
// A primitive has no variant to choose, since a variant is told by a field of an object.
func plainRules(rules node) bool {
	if _, found := rules["schema"]; found {
		return false
	}
	if _, found := rules["oneOf"]; found {
		return false
	}
	_, found := rules["mutations"]
	return !found
}

func (g *reading) follow(reference node, value any, depth int, hops int) any {
	target := referenceOf(reference, g.resolve)
	// Validating fails closed at the same depth, so nothing past it needs reading.
	if target == nil || depth >= maxReferenceDepth {
		return value
	}
	key, isObject := objectKeyOf(value)
	if !isObject {
		return g.readAt(target, value, depth+1, hops+1)
	}
	entryKey := readKey{value: key, target: identity(target)}
	if entry, found := g.known[entryKey]; found {
		return entry.read
	}
	found := g.readAt(target, value, depth+1, hops+1)
	g.known[entryKey] = readEntry{value: value, target: target, read: found}
	return found
}

func (g *reading) fieldsOf(object node, value map[string]any, depth int) any {
	properties := asMap(object["properties"])
	additional := object["additionalProperties"]
	var copied map[string]any
	var empty []string
	for key, given := range value {
		field, own := properties[key]
		if !own {
			field = additional
		}
		if asMap(field) == nil {
			continue
		}
		absent := (!g.keepExcluded && isExcluded(field)) || (isBlank(given) && child(resolveNode(field, g.resolve), "blank") == "absent")
		var found any
		if !absent {
			found = g.readAt(field, given, depth, 0)
			if own && isEmptyObject(found) && holdsObject(field, g.resolve) {
				empty = append(empty, key)
			}
			if !absent && identical(found, given) {
				continue
			}
		}
		if copied == nil {
			copied = merged(value)
		}
		if absent {
			delete(copied, key)
		} else {
			copied[key] = found
		}
	}
	if len(empty) > 0 {
		read := value
		if copied != nil {
			read = copied
		}
		if untouched := notAskedFor(object, read, empty); len(untouched) > 0 {
			if copied == nil {
				copied = merged(value)
			}
			for _, key := range untouched {
				delete(copied, key)
			}
		}
	}
	if copied != nil {
		return copied
	}
	return value
}

func (g *reading) under(rules any, value any, depth int, hops int) any {
	object := asMap(rules)
	if object == nil {
		return value
	}
	if _, isReference := object["schema"].(string); isReference {
		return g.follow(object, value, depth, hops)
	}
	if variant := variantFor(object, value, g.resolve); variant != nil {
		// Fields of a variant the value is not are left over from another choice, as an excluded one is.
		own := value
		if stray := strayFields(object, value, g.resolve); !g.keepExcluded && len(stray) > 0 {
			copied := merged(value)
			for _, key := range stray {
				delete(copied, key)
			}
			own = copied
		}
		return g.readAt(variant, own, depth, hops+1)
	}
	if _, isOneOf := asList(object["oneOf"]); isOneOf {
		if branch := soleBranch(object, value, g.resolve); branch != nil {
			return g.readAt(branch, value, depth, hops+1)
		}
		if g.settling {
			if entry, found := g.taken[takenKey{oneOf: identity(object), value: takenKeyOf(value)}]; found {
				return g.readAt(entry.branch, entry.read, depth, hops+1)
			}
		}
		return value
	}
	switch v := value.(type) {
	case string:
		if object["trim"] == true {
			return trimmed(v)
		}
		return v
	case []any:
		items := asMap(object["items"])
		if items == nil {
			return value
		}
		var read []any
		for index, item := range v {
			found := g.readAt(items, item, depth, 0)
			if read == nil && !identical(found, item) {
				read = make([]any, len(v))
				copy(read, v[:index])
			}
			if read != nil {
				read[index] = found
			}
		}
		if read != nil {
			return read
		}
		return value
	case map[string]any:
		return g.fieldsOf(object, v, depth)
	}
	return value
}

// excludes reports whether the field at a path from a node, or one it sits in, is excluded, for a value already read.
func (g *reading) excludes(object any, path []string, value any) bool {
	current := object
	at := value
	for _, part := range path {
		rules := g.adjust(current, at)
		for depth := 0; depth < maxReferenceDepth; depth++ {
			reference := asMap(rules)
			if _, isReference := reference["schema"].(string); !isReference {
				break
			}
			rules = g.adjust(referenceOf(reference, g.resolve), at)
		}
		properties := child(resolveNodeAt(rules, g.resolve, at), "properties")
		current = child(properties, part)
		// Neither an excluded field applies, nor one of a variant the value does not say it is.
		if isExcluded(current) {
			return true
		}
		if current == nil {
			if object := asMap(rules); object != nil && ofVariant(object, part, g.resolve) {
				return true
			}
		}
		at = child(at, part)
	}
	return false
}

// took notes the branch that took a value under a oneOf its kind could not choose from, and the value as that branch read it.
func (g *reading) took(object node, value any, branch any, read any) {
	g.taken[takenKey{oneOf: identity(object), value: takenKeyOf(value)}] = taken{oneOf: object, value: value, branch: branch, read: read}
	g.differs = g.differs || !identical(read, value)
}

// settled gives what validating answers with: a value already read and judged, with each branch noted reading its part.
func (g *reading) settled(object any, value any) any {
	if !g.differs {
		return value
	}
	g.known = map[readKey]readEntry{}
	g.settling = true
	found := g.readAt(object, value, 0, 0)
	g.settling = false
	g.known = map[readKey]readEntry{}
	return found
}
