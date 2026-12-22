package schemas

import (
	"math"
	"strconv"
	"strings"
)

// reader reads an attribute, a global variable or a feature's variable in the schema's evaluation,
// as a condition's valueFrom does, and says false for one with no value.
type reader func(source map[string]any) (any, bool)

// readKeywordNames are the keywords whose value a schema can read when it validates, rather than hold.
var readKeywordNames = []string{
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
	"minLength", "maxLength", "minItems", "maxItems", "enum",
}

// fixedKeywordNames hold a number or text and cannot read one in this release.
var fixedKeywordNames = []string{"multipleOf", "pattern", "uniqueItems", "type"}

var sourceKeys = []string{"attribute", "variable", "feature", "path", "lookup", "key", "ifMissing"}

// sourceFields name what a source outside the schema is named by.
var sourceFields = []string{"attribute", "variable", "feature", "path"}

func contains(list []string, item string) bool {
	for _, each := range list {
		if each == item {
			return true
		}
	}
	return false
}

// readProblem is why a read gave no value a keyword can use.
type readProblem struct {
	code    string
	keyword string
	read    string
}

// skippedRead is a keyword that ifMissing left out.
type skippedRead struct {
	keyword string
	read    string
}

// resolvedKeywords are a node's keywords with every read replaced by its value.
type resolvedKeywords struct {
	rules   node
	problem *readProblem
	skipped []skippedRead
}

// readKeywords gives the keywords of a node that read their value, since no keyword that can be one holds a map otherwise.
func readKeywords(object node) []string {
	var names []string
	for _, keyword := range readKeywordNames {
		if asMap(object[keyword]) != nil {
			names = append(names, keyword)
		}
	}
	return names
}

// isDefaultRead reports whether an annotation's default is a read: a map that names one, on a field that is no object.
func isDefaultRead(object node) bool {
	value := asMap(asMap(object["annotations"])["default"])
	if value == nil || object["type"] == "object" {
		return false
	}
	for key := range value {
		if !contains(sourceKeys, key) {
			return false
		}
	}
	return has(value, "attribute") || has(value, "variable") || has(value, "lookup")
}

// unsupportedPart gives what a lookup's table or key holds that this release does not know, as the
// rest of a keyword's path, or false: a source, or the one thing only it can be, a table or an input.
func unsupportedPart(part any, own string) (string, bool) {
	object := asMap(part)
	if object == nil {
		return "", true
	}
	for _, key := range sortedKeys(object) {
		if key != own && !contains(sourceFields, key) {
			return "." + key, true
		}
	}
	if has(object, "attribute") || has(object, "variable") || has(object, own) {
		return "", false
	}
	return "", true
}

// unsupportedRead gives the part of a node's reads this release does not know, as a keyword's path,
// such as maximum.sum. A source, or a way to treat a missing one, from a newer release fails
// closed, as a newer keyword does.
func unsupportedRead(object node) (string, bool) {
	for _, keyword := range fixedKeywordNames {
		if asMap(object[keyword]) != nil {
			return keyword, true
		}
	}
	for _, keyword := range readKeywords(object) {
		source := asMap(object[keyword])
		for _, key := range sortedKeys(source) {
			if !contains(sourceKeys, key) {
				return keyword + "." + key, true
			}
		}
		if has(source, "lookup") {
			if table, found := unsupportedPart(source["lookup"], "table"); found {
				return keyword + ".lookup" + table, true
			}
			if key, found := unsupportedPart(source["key"], "input"); found {
				return keyword + ".key" + key, true
			}
		} else if !has(source, "attribute") && !has(source, "variable") {
			return keyword, true
		}
		if ifMissing, found := source["ifMissing"]; found {
			if text, isText := ifMissing.(string); !(isText && (text == "fail" || text == "skip")) && !has(ifMissing, "value") {
				return keyword + ".ifMissing", true
			}
		}
	}
	return "", false
}

// readSource gives what a source holds: an input of the object around the field, an entry of a table
// by a key of any kind, or what the SDK reads. It says false without a value.
func readSource(source node, read reader, around any) (any, bool) {
	if input, isText := source["input"].(string); isText {
		return readInput(around, input)
	}
	lookup := asMap(source["lookup"])
	if lookup == nil {
		return read(source)
	}
	var key any
	found := false
	if keySource := asMap(source["key"]); keySource != nil {
		key, found = readSource(keySource, read, around)
	}
	var text string
	switch k := key.(type) {
	case string:
		text = k
	case bool:
		text = strconv.FormatBool(k)
	default:
		n, isNumber := number(key)
		if !found || !isNumber {
			return nil, false
		}
		text = numberText(n)
	}
	if !found {
		return nil, false
	}
	table := asMap(lookup["table"])
	if table == nil {
		value, _ := read(lookup)
		table = asMap(value)
	}
	entry, present := table[text]
	return entry, present
}

// inputsOfSource calls back with the fields of the object around a field that a source reads, through a lookup's key.
func inputsOfSource(source any, found func(path string)) {
	object := asMap(source)
	if object == nil {
		return
	}
	if input, isText := object["input"].(string); isText {
		found(input)
	}
	inputsOfSource(object["key"], found)
}

// describeSource says in words where a read comes from, for a diagnostic.
func describeSource(source node) string {
	if lookup := asMap(source["lookup"]); lookup != nil {
		table := "a table"
		if asMap(lookup["table"]) == nil {
			table = describeSource(lookup)
		}
		key := "no key"
		if keySource := asMap(source["key"]); keySource != nil {
			key = describeSource(keySource)
		}
		return "the entry of " + table + " for " + key
	}
	if input, found := source["input"]; found {
		return "input " + stringify(input)
	}
	if attribute, found := source["attribute"]; found {
		return "attribute " + stringify(attribute)
	}
	if feature, found := source["feature"]; found {
		return "variable " + stringify(source["variable"]) + " of feature " + stringify(feature)
	}
	return "variable " + stringify(source["variable"])
}

// keywordFits reports whether a value that was read can be a keyword's: a finite bound, a whole length or count, or a list.
func keywordFits(keyword string, value any) bool {
	if keyword == "enum" {
		_, isList := value.([]any)
		return isList
	}
	n, isNumber := number(value)
	if !isNumber || math.IsNaN(n) || math.IsInf(n, 0) {
		return false
	}
	return strings.HasSuffix(keyword, "imum") || (n == math.Trunc(n) && n >= 0)
}

// resolveKeywords gives a node's keywords with each read answered. It stops at the first read with no
// value the keyword can use, unless the read says to skip the keyword or what to use instead. Null
// counts as no value, since no keyword takes it.
func resolveKeywords(object node, names []string, read reader, around any) resolvedKeywords {
	rules := make(node, len(object))
	for key, value := range object {
		rules[key] = value
	}
	resolved := resolvedKeywords{rules: rules}
	for _, keyword := range names {
		source := asMap(object[keyword])
		value, found := readSource(source, read, around)
		if !found || value == nil {
			ifMissing := source["ifMissing"]
			// A form not filled in yet has no value for a field a lookup is keyed by, which is no fault of the
			// schema's, so the limit waits for it, as an entry waits, and says nothing. A value ifMissing gives
			// is what the author said to use without one.
			if asMap(ifMissing) == nil && waitsForKey(source, around) {
				delete(rules, keyword)
				continue
			}
			if ifMissing == "skip" {
				resolved.skipped = append(resolved.skipped, skippedRead{keyword: keyword, read: describeSource(source)})
				delete(rules, keyword)
				continue
			}
			fallback := asMap(ifMissing)
			if fallback == nil {
				resolved.problem = &readProblem{code: "schema_read_missing", keyword: keyword, read: describeSource(source)}
				return resolved
			}
			value = fallback["value"]
		}
		if !keywordFits(keyword, value) {
			resolved.problem = &readProblem{code: "schema_read_invalid", keyword: keyword, read: describeSource(source)}
			return resolved
		}
		rules[keyword] = value
	}
	return resolved
}

// describeKeywords gives a node as a form reads it: each keyword with its value, and without the ones
// whose value is missing or does not fit, which validating reports. An annotation's default that is
// read is answered too, or left out.
func describeKeywords(object node, read reader, around any) node {
	described := object
	copied := false
	for _, keyword := range readKeywords(object) {
		resolved := resolveKeywords(object, []string{keyword}, read, around)
		if !copied {
			described, copied = merged(object), true
		}
		if value, found := resolved.rules[keyword]; resolved.problem != nil || !found || value == nil {
			delete(described, keyword)
		} else {
			described[keyword] = value
		}
	}
	if isDefaultRead(object) {
		annotations := merged(object["annotations"])
		source := asMap(annotations["default"])
		value, found := readSource(source, read, around)
		if !found || value == nil {
			if fallback := asMap(source["ifMissing"]); fallback != nil {
				value, found = fallback["value"], true
			}
		}
		if !found || value == nil {
			delete(annotations, "default")
		} else {
			annotations["default"] = value
		}
		described = merged(described, map[string]any{"annotations": annotations})
	}
	return described
}

// waitsForKey reports whether a source is a lookup keyed by a field of the object around, which has no value yet.
func waitsForKey(source node, around any) bool {
	if asMap(source["lookup"]) == nil {
		return false
	}
	key := asMap(source["key"])
	path, isInput := key["input"].(string)
	if key == nil || !isInput {
		return false
	}
	value, found := readInput(around, path)
	return !found || value == nil
}
