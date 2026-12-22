package schemas

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

var numberPattern = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// integerPattern is what an integer field reads: a sign and digits, so 55.000 or 1e3 stay text its type refuses.
var integerPattern = regexp.MustCompile(`^[+-]?\d+$`)

// maxSafeInteger is the largest whole number a double holds exactly.
const maxSafeInteger = 9007199254740991

// listedType gives the one kind every listed value has, so enum: [1, 2] reads as a number, or empty.
func listedType(values []any) string {
	kind := ""
	for _, value := range values {
		if value == nil {
			continue
		}
		var each string
		switch value.(type) {
		case string:
			each = "string"
		case bool:
			each = "boolean"
		default:
			if _, isNumber := number(value); isNumber {
				each = "number"
			} else {
				return ""
			}
		}
		if kind != "" && each != kind {
			return ""
		}
		kind = each
	}
	if kind == "number" || kind == "boolean" {
		return kind
	}
	return ""
}

// fieldType gives the type the rules a field's text is read by say: a nullable field's are its other branch's.
func fieldType(value any, resolve resolver) string {
	resolved := resolveNode(value, resolve)
	if resolved == nil {
		return ""
	}
	if kind, isText := resolved["type"].(string); isText {
		return kind
	}
	if options, isList := asList(resolved["enum"]); isList {
		return listedType(options)
	}
	if constant, found := resolved["const"]; found {
		return listedType([]any{constant})
	}
	if _, isList := asList(resolved["oneOf"]); isList {
		if branch := nonNullBranch(resolved, resolve, nil); branch != nil {
			kind, _ := branch["type"].(string)
			return kind
		}
	}
	return ""
}

// readText gives text from a form, read by the type it fills.
func readText(raw string, kind string) any {
	switch kind {
	case "integer", "number":
		text := trimmed(raw)
		if pattern := numberPattern; (kind == "integer" && !integerPattern.MatchString(text)) || (kind == "number" && !pattern.MatchString(text)) {
			return raw
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil && !math.IsInf(parsed, 0) {
			return raw
		}
		// One a number cannot hold stays the text it was, which its rules refuse, rather than another number.
		held := !math.IsInf(parsed, 0) && !math.IsNaN(parsed)
		if kind == "integer" && parsed == math.Trunc(parsed) {
			held = held && math.Abs(parsed) <= maxSafeInteger
		}
		if held {
			return parsed
		}
		return raw
	case "boolean":
		switch raw {
		case "on", "true":
			return true
		case "false":
			return false
		}
	}
	return raw
}

// maxFormSteps is the most steps a form name can have.
const maxFormSteps = 256

// maxFormName is the longest form name, or field path, kept for the next request.
const maxFormName = 256

// isUnsafeKey is a key that leads to an object's prototype, which no name a form posts may reach.
func isUnsafeKey(key string) bool {
	return key == "__proto__" || key == "prototype" || key == "constructor"
}

// formRows is a list as it is read: its rows by index, then those [] or a repeated name add, in the order
// they were posted. Its rows are numbered from 0 in that order once everything is read, so a form that
// removed a row reads the rest.
type formRows struct {
	byIndex map[int]any
	added   []any
}

func isHolder(value any) bool {
	if _, isRows := value.(*formRows); isRows {
		return true
	}
	return asMap(value) != nil
}

// setAt sets a value at a path in the form read so far, making the objects and lists on the way. With
// keep, an existing value stays. A path whose steps do not fit what is there, such as an index into an
// object, sets nothing.
func setAt(root map[string]any, steps []step, value any, keep bool) {
	var holder any = root
	for index, s := range steps {
		last := index == len(steps)-1
		child := func(existing any) any {
			if isHolder(existing) {
				return existing
			}
			if !last && (steps[index+1].kind == stepIndex || steps[index+1].kind == stepItems) {
				return &formRows{byIndex: map[int]any{}}
			}
			return map[string]any{}
		}
		if rows, isRows := holder.(*formRows); isRows {
			if s.kind == stepItems {
				var made any = value
				if !last {
					made = child(nil)
				}
				rows.added = append(rows.added, made)
				if last {
					return
				}
				holder = made
				continue
			}
			if s.kind != stepIndex {
				return
			}
			existing, has := rows.byIndex[s.index]
			if last {
				if !keep || !has {
					rows.byIndex[s.index] = value
				}
				return
			}
			made := child(existing)
			rows.byIndex[s.index] = made
			holder = made
			continue
		}
		if s.kind != stepKey {
			return
		}
		object := holder.(map[string]any)
		existing, has := object[s.key]
		if last {
			if !keep || !has {
				object[s.key] = value
			}
			return
		}
		made := child(existing)
		object[s.key] = made
		holder = made
	}
}

// finishRows gives a value as it was read, with each list's rows numbered from 0 in index order, then those added.
func finishRows(value any) any {
	switch v := value.(type) {
	case *formRows:
		indexes := make([]int, 0, len(v.byIndex))
		for index := range v.byIndex {
			indexes = append(indexes, index)
		}
		sort.Ints(indexes)
		rows := make([]any, 0, len(indexes)+len(v.added))
		for _, index := range indexes {
			rows = append(rows, finishRows(v.byIndex[index]))
		}
		for _, row := range v.added {
			rows = append(rows, finishRows(row))
		}
		return rows
	case map[string]any:
		for key, item := range v {
			v[key] = finishRows(item)
		}
	}
	return value
}

// keepRow keeps the row an empty input sits in, so a row whose inputs were all empty is still posted.
func keepRow(result map[string]any, steps []step, object any, resolve resolver) {
	for end := len(steps) - 1; end >= 0; end-- {
		if steps[end].kind != stepIndex {
			continue
		}
		row := steps[:end+1]
		if found, ok := locate(resolve, object, row, lookup{}, nil); ok && isObjectNode(resolveNode(found.node, resolve)) {
			setAt(result, row, map[string]any{}, true)
			return
		}
	}
}

// settle settles a value read from a form by its schema. A row of objects no input named reads as an
// empty object, so every row keeps its index, while other lists close their gaps. An unchecked box
// reads as false, and a required list with nothing chosen as an empty one, since neither sends
// anything. That holds at every depth, so an object nothing was sent for holds them too, unless it is
// one of the objects around it, as in a schema that references itself. An optional one is filled only
// when that is all it requires, so one that needs a text field stays absent. above names those
// objects: a schema by its hash, which a view's copies keep, and any other object by itself.
func settle(object any, value any, resolve resolver, above []any, absentRow bool) any {
	resolved := resolveNodeAt(object, resolve, value)
	var rules node
	if resolved != nil {
		rules = nonNullBranch(resolved, resolve, value)
	}
	if list, isList := value.([]any); isList {
		var items any
		if rules != nil && rules["type"] == "array" {
			items = rules["items"]
		}
		settled := make([]any, len(list))
		for index, item := range list {
			settled[index] = settle(items, item, resolve, above, false)
		}
		return settled
	}
	fields, isObject := value.(map[string]any)
	if !isObject || rules == nil {
		return value
	}
	var self any = identity(rules)
	if hash, isText := rules["hash"].(string); isText && hash != "" {
		self = hash
	}
	if absentRow {
		for _, earlier := range above {
			if earlier == self {
				return value
			}
		}
	}
	inside := append(append([]any{}, above...), self)
	properties := asMap(rules["properties"])
	required := map[string]bool{}
	if list, ok := asList(rules["required"]); ok {
		for _, key := range list {
			if text, isText := key.(string); isText {
				required[text] = true
			}
		}
	}
	for _, key := range sortedKeys(fields) {
		field, listed := properties[key]
		if !listed {
			field = rules["additionalProperties"]
		}
		fields[key] = settle(field, fields[key], resolve, inside, false)
	}
	for _, key := range sortedKeys(properties) {
		if _, present := fields[key]; present {
			continue
		}
		switch fieldType(properties[key], resolve) {
		case "boolean":
			fields[key] = false
		case "array":
			if required[key] {
				fields[key] = []any{}
			}
		case "object":
			filled, _ := settle(properties[key], map[string]any{}, resolve, inside, true).(map[string]any)
			// An optional object is filled only when what it fills in is all it needs, so one with a
			// required text field nobody sent stays absent rather than failing.
			needs := []any(nil)
			if resolvedField := resolveNode(properties[key], resolve); resolvedField != nil {
				if branch := nonNullBranch(resolvedField, resolve, nil); branch != nil {
					needs, _ = asList(branch["required"])
				}
			}
			complete := needs != nil
			for _, name := range needs {
				if text, isText := name.(string); !isText || !has(filled, text) {
					complete = false
				}
			}
			if len(filled) > 0 && (required[key] || needs == nil || complete) {
				fields[key] = filled
			}
		}
	}
	return value
}

// stepsKept holds the parsed names a form posts, which are the same from one request to the next. It is
// bounded, since a name is whatever a request says, and starts again past that. Steps are only read.
var (
	stepsMu   sync.RWMutex
	stepsKept = map[string][]step{}
)

const maxStepsKept = 1024

func formSteps(name string) []step {
	stepsMu.RLock()
	kept, found := stepsKept[name]
	stepsMu.RUnlock()
	if found {
		return kept
	}
	steps := parsePath(name)
	if len(name) <= maxFormName {
		stepsMu.Lock()
		if len(stepsKept) >= maxStepsKept {
			stepsKept = map[string][]step{}
		}
		stepsKept[name] = steps
		stepsMu.Unlock()
	}
	return steps
}

// formEntry is one name and text of a posted form.
type formEntry struct{ name, raw string }

// entriesOf lists form data as it was posted: a raw body as its pairs in order, and url.Values, which
// keeps no order across names, in name order, the values of a name in the order they were posted.
func entriesOf(data any) []formEntry {
	switch v := data.(type) {
	case string:
		return bodyEntries(v)
	case []byte:
		return bodyEntries(string(v))
	case url.Values:
		return mapEntries(v)
	case map[string][]string:
		return mapEntries(v)
	case [][2]string:
		entries := make([]formEntry, len(v))
		for index, pair := range v {
			entries[index] = formEntry{pair[0], pair[1]}
		}
		return entries
	case []FormPair:
		entries := make([]formEntry, len(v))
		for index, pair := range v {
			entries[index] = formEntry{pair.Name, pair.Value}
		}
		return entries
	case nil:
		return nil
	}
	panic(fmt.Sprintf("schemas: FromFormData reads url.Values, a map[string][]string, a raw body as a string or []byte, or ordered pairs as [][2]string or []FormPair, not %T", data))
}

// FormPair is one name and value of a posted form, for pairs in the order they were posted.
type FormPair struct{ Name, Value string }

func mapEntries(data map[string][]string) []formEntry {
	names := make([]string, 0, len(data))
	count := 0
	for name, values := range data {
		names = append(names, name)
		count += len(values)
	}
	sort.Strings(names)
	entries := make([]formEntry, 0, count)
	for _, name := range names {
		for _, raw := range data[name] {
			entries = append(entries, formEntry{name, raw})
		}
	}
	return entries
}

// bodyEntries reads an application/x-www-form-urlencoded body as URLSearchParams does: pairs split at
// & in the order posted, + as a space, and a % that is not followed by two hex digits kept as it is.
func bodyEntries(body string) []formEntry {
	entries := make([]formEntry, 0, strings.Count(body, "&")+1)
	for len(body) > 0 {
		pair := body
		if cut := strings.IndexByte(body, '&'); cut >= 0 {
			pair, body = body[:cut], body[cut+1:]
		} else {
			body = ""
		}
		if pair == "" {
			continue
		}
		name, raw := pair, ""
		if cut := strings.IndexByte(pair, '='); cut >= 0 {
			name, raw = pair[:cut], pair[cut+1:]
		}
		entries = append(entries, formEntry{formUnescape(name), formUnescape(raw)})
	}
	return entries
}

func hexValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func formUnescape(text string) string {
	if !strings.ContainsAny(text, "%+") {
		return wellFormed(text)
	}
	out := make([]byte, 0, len(text))
	for index := 0; index < len(text); index++ {
		switch c := text[index]; {
		case c == '+':
			out = append(out, ' ')
		case c == '%' && index+2 < len(text) && hexValue(text[index+1]) >= 0 && hexValue(text[index+2]) >= 0:
			out = append(out, byte(hexValue(text[index+1])<<4|hexValue(text[index+2])))
			index += 2
		default:
			out = append(out, c)
		}
	}
	return wellFormed(string(out))
}

// wellFormed reads bytes as UTF-8 as URLSearchParams does: each maximal run of an incomplete sequence is one U+FFFD.
func wellFormed(text string) string {
	if utf8.ValidString(text) {
		return text
	}
	out := make([]byte, 0, len(text)+8)
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		if r != utf8.RuneError || size > 1 {
			out = append(out, text[index:index+size]...)
			index += size
			continue
		}
		out = append(out, "\uFFFD"...)
		index += invalidLength(text[index:])
	}
	return string(out)
}

// invalidLength is the length of the maximal start of a valid sequence at the front of text, or 1.
func invalidLength(text string) int {
	lower, upper := byte(0x80), byte(0xBF)
	needed := 0
	switch lead := text[0]; {
	case lead >= 0xC2 && lead <= 0xDF:
		needed = 1
	case lead >= 0xE0 && lead <= 0xEF:
		needed = 2
		if lead == 0xE0 {
			lower = 0xA0
		} else if lead == 0xED {
			upper = 0x9F
		}
	case lead >= 0xF0 && lead <= 0xF4:
		needed = 3
		if lead == 0xF0 {
			lower = 0x90
		} else if lead == 0xF4 {
			upper = 0x8F
		}
	default:
		return 1
	}
	length := 1
	for ; length <= needed && length < len(text); length++ {
		if text[length] < lower || text[length] > upper {
			break
		}
		lower, upper = 0x80, 0xBF
	}
	return length
}

// readFormData reads what a browser posts by a schema's types: names such as address.city or
// items[0].name nest, a name given several times fills an array field, an empty string is absent, or
// null for a nullable field, numbers and booleans are read from their text, and names the schema does
// not describe are left out. So is a name with an index no smaller than the number of entries, and
// one that would leave the lists more gaps than that number, since no form sends either. Names are
// read in the order posted for a raw body, and in name order for url.Values, which keeps none.
func readFormData(object any, entries []formEntry, resolve resolver) any {
	result := map[string]any{}

	for _, each := range entries {
		steps := formSteps(each.name)
		skip := len(steps) == 0 || len(steps) > maxFormSteps
		for _, s := range steps {
			skip = skip || (s.kind == stepKey && isUnsafeKey(s.key))
		}
		if skip {
			continue
		}
		field, ok := locate(resolve, object, steps, lookup{}, nil)
		if !ok {
			continue
		}
		if each.raw == "" {
			// Clearing a nullable field is how a form sets it to null.
			if takesNull(field.node, resolve, map[uintptr]bool{}) && fieldType(field.node, resolve) != "array" {
				setAt(result, steps, nil, false)
			} else if steps[len(steps)-1].kind == stepIndex && !isObjectNode(resolveNode(field.node, resolve)) {
				// A list's item is a value, so an empty one keeps its place.
				setAt(result, steps, "", false)
			} else {
				keepRow(result, steps, object, resolve)
			}
			continue
		}
		// A name given several times, or written tags[], fills an array field.
		if resolved := resolveNode(field.node, resolve); resolved != nil && resolved["type"] == "array" && steps[len(steps)-1].kind != stepItems {
			steps = append(append([]step{}, steps...), step{kind: stepItems})
			if field, ok = locate(resolve, object, steps, lookup{}, nil); !ok {
				continue
			}
		}
		setAt(result, steps, readText(each.raw, fieldType(field.node, resolve)), false)
	}
	return settle(object, finishRows(result), resolve, nil, false)
}
