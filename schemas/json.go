package schemas

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"
)

// node is a schema node as the datafile holds it.
type node = map[string]any

// absent marks a value that is not there, which differs from a JSON null.
type absentValue struct{}

var absent any = absentValue{}

func asMap(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func asList(value any) ([]any, bool) {
	list, ok := value.([]any)
	return list, ok
}

func asString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

// number gives a number's value as a float64, as JavaScript holds every number.
func number(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint64:
		return float64(v), true
	case json.Number:
		// One too large for a double is infinite, and so no number a rule takes.
		parsed, err := v.Float64()
		return parsed, err == nil || math.IsInf(parsed, 0)
	}
	return 0, false
}

func isFiniteNumber(value any) bool {
	n, ok := number(value)
	return ok && !math.IsInf(n, 0) && !math.IsNaN(n)
}

func isInteger(value any) bool {
	n, ok := number(value)
	return ok && isFiniteNumber(value) && math.Trunc(n) == n
}

func isPrimitive(value any) bool {
	switch value.(type) {
	case nil, string, bool:
		return true
	}
	return isFiniteNumber(value)
}

// codePointLength is a string's length in code points, as JSON Schema counts it, so an emoji counts one.
func codePointLength(value string) int {
	return utf8.RuneCountInString(value)
}

// same is deep equality of JSON values: lists item by item, objects key by key in any order, numbers by value.
func same(first any, second any) bool {
	if first == nil || second == nil {
		return first == nil && second == nil
	}
	if a, ok := number(first); ok {
		b, ok := number(second)
		return ok && a == b
	}
	switch a := first.(type) {
	case string:
		b, ok := second.(string)
		return ok && a == b
	case bool:
		b, ok := second.(bool)
		return ok && a == b
	case []any:
		b, ok := second.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for index := range a {
			if !same(a[index], b[index]) {
				return false
			}
		}
		return true
	case map[string]any:
		b, ok := second.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for key, value := range a {
			other, found := b[key]
			if !found || !same(value, other) {
				return false
			}
		}
		return true
	}
	return false
}

// kindOf names the kind of a value, as an issue names what it received.
func kindOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case string:
		return "string"
	case bool:
		return "boolean"
	case absentValue:
		return "undefined"
	}
	if n, ok := number(value); ok {
		if math.IsNaN(n) {
			return "NaN"
		}
		if math.IsInf(n, 1) {
			return "Infinity"
		}
		if math.IsInf(n, -1) {
			return "-Infinity"
		}
		return "number"
	}
	return strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(typeName(value), "*"), "main."))
}

func typeName(value any) string {
	name := strings.TrimPrefix(strings.TrimPrefix(fmtType(value), "*"), "[]")
	if index := strings.LastIndex(name, "."); index != -1 {
		name = name[index+1:]
	}
	return name
}

// maxPlainDepth is how deep a value can nest and still be validated. A value nested deeper fails
// closed, since walking it, or encoding it as JSON, could run out of stack, which Go cannot recover.
const maxPlainDepth = 100000

// plain gives a value as JSON decodes it: maps, lists, strings, float64 numbers,
// booleans and nil. Structs, typed maps and slices, integers and json.RawMessage
// go through encoding/json, so json tags and omitempty apply. A value nested deeper than
// maxPlainDepth is nil.
func plain(value any) any {
	found, _ := plainValue(value)
	return found
}

// plainValue is plain, and says false for a value nested deeper than maxPlainDepth.
func plainValue(value any) (any, bool) {
	pure, nested := scanQuick(value, 0)
	deep := false
	if nested {
		pure, deep = scanPlain(value)
	}
	if deep {
		return nil, false
	}
	if pure {
		return value, true
	}
	data, err := json.Marshal(value)
	if err != nil {
		// Kept as it is, so an issue names its kind.
		return value, true
	}
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return value, true
	}
	return doubles(decoded), true
}

// doubles reads the numbers of a value just decoded as float64, as encoding/json does, and leaves
// those that need it as the json.Number they are.
func doubles(value any) any {
	switch v := value.(type) {
	case json.Number:
		if read, err := v.Float64(); err == nil && !needsNumber(v) {
			return read
		}
	case []any:
		for index, item := range v {
			v[index] = doubles(item)
		}
	case map[string]any:
		for key, item := range v {
			v[key] = doubles(item)
		}
	}
	return value
}

// needsNumber says whether a float64 would change a whole number, as it does a large id, or cannot hold
// it. It stays a json.Number then, so what validating gives back names the same record.
func needsNumber(value json.Number) bool {
	read, err := value.Float64()
	if err != nil {
		return true
	}
	if math.Abs(read) < 1<<53 || strings.ContainsAny(string(value), ".eE") {
		return false
	}
	whole, _ := big.NewFloat(read).Int(nil)
	return whole.String() != string(value)
}

// quickDepth is how deep scanQuick recurses before it hands a value to scanPlain, which does not.
const quickDepth = 64

// scanQuick says whether a value holds only what JSON decodes to, without allocating, and whether it
// nests deeper than quickDepth, in which case scanPlain answers.
func scanQuick(value any, depth int) (pure bool, nested bool) {
	switch v := value.(type) {
	case nil, string, bool, float64:
		return true, false
	case json.Number:
		return needsNumber(v), false
	case []any:
		if depth >= quickDepth {
			return false, true
		}
		pure = true
		for _, item := range v {
			itemPure, itemNested := scanQuick(item, depth+1)
			if itemNested {
				return false, true
			}
			pure = pure && itemPure
		}
		return pure, false
	case map[string]any:
		if depth >= quickDepth {
			return false, true
		}
		pure = true
		for _, item := range v {
			itemPure, itemNested := scanQuick(item, depth+1)
			if itemNested {
				return false, true
			}
			pure = pure && itemPure
		}
		return pure, false
	}
	return false, false
}

// scanPlain walks a value without recursion, and says whether it holds only what JSON decodes to,
// and whether it nests deeper than maxPlainDepth. Anything else is a leaf it cannot look inside.
func scanPlain(value any) (pure bool, deep bool) {
	switch value.(type) {
	case nil, string, bool, float64:
		return true, false
	case []any, map[string]any:
	default:
		return false, false
	}
	type level struct {
		value any
		depth int
	}
	pure = true
	stack := []level{{value, 1}}
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.depth > maxPlainDepth {
			return pure, true
		}
		push := func(item any) {
			switch v := item.(type) {
			case nil, string, bool, float64:
			case json.Number:
				pure = pure && needsNumber(v)
			case []any, map[string]any:
				stack = append(stack, level{item, top.depth + 1})
			default:
				pure = false
			}
		}
		switch v := top.value.(type) {
		case []any:
			for _, item := range v {
				push(item)
			}
		case map[string]any:
			for _, item := range v {
				push(item)
			}
		}
	}
	return pure, false
}

// numberText writes a number as JavaScript does: 2 for 2.0, 0.0001, 1e+21.
func numberText(value float64) string {
	if math.IsNaN(value) {
		return "NaN"
	}
	if math.IsInf(value, 1) {
		return "Infinity"
	}
	if math.IsInf(value, -1) {
		return "-Infinity"
	}
	if value == 0 {
		return "0"
	}
	magnitude := math.Abs(value)
	if magnitude >= 1e21 || magnitude < 1e-6 {
		text := strconv.FormatFloat(value, 'e', -1, 64)
		mantissa, exponent, _ := strings.Cut(text, "e")
		sign := "+"
		if strings.HasPrefix(exponent, "-") {
			sign = "-"
		}
		exponent = strings.TrimLeft(strings.TrimLeft(exponent, "+-"), "0")
		if exponent == "" {
			exponent = "0"
		}
		return mantissa + "e" + sign + exponent
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// stringify writes JSON text as JavaScript's JSON.stringify does, for messages.
func stringify(value any) string {
	var out strings.Builder
	write(&out, value)
	return out.String()
}

func write(out *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case string:
		out.WriteString(quote(v))
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case []any:
		out.WriteByte('[')
		for index, item := range v {
			if index > 0 {
				out.WriteByte(',')
			}
			write(out, item)
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				out.WriteByte(',')
			}
			out.WriteString(quote(key))
			out.WriteByte(':')
			write(out, v[key])
		}
		out.WriteByte('}')
	default:
		if n, ok := number(value); ok {
			if isFiniteNumber(value) {
				out.WriteString(numberText(n))
			} else {
				out.WriteString("null")
			}
			return
		}
		out.WriteString(quote(typeName(value)))
	}
}

func quote(text string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, character := range text {
		switch character {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			if character < 0x20 {
				out.WriteString(`\u00`)
				out.WriteString(strconv.FormatInt(int64(character)>>4, 16))
				out.WriteString(strconv.FormatInt(int64(character)&15, 16))
			} else {
				out.WriteRune(character)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// objectKey names a map or a list by where it lives, so a value nobody changes is found again by
// identity, as a map keyed by an object would in JavaScript. Whoever keeps one keeps the value too,
// so the address stays its own.
type objectKey struct {
	pointer uintptr
	length  int
}

// objectKeyOf gives the key of a map or a list, and false for any other value.
func objectKeyOf(value any) (objectKey, bool) {
	switch v := value.(type) {
	case map[string]any:
		return objectKey{pointer: reflect.ValueOf(v).Pointer()}, true
	case []any:
		if len(v) == 0 {
			// Every empty list is the same one, and reads the same.
			return objectKey{}, true
		}
		return objectKey{pointer: uintptr(unsafe.Pointer(&v[0])), length: len(v)}, true
	}
	return objectKey{}, false
}

// identical reports whether two values are one and the same: a map or a list by identity, and any
// other value by what it is, as Object.is says.
func identical(first any, second any) bool {
	if key, isObject := objectKeyOf(first); isObject {
		other, otherIsObject := objectKeyOf(second)
		if !otherIsObject {
			return false
		}
		_, firstIsMap := first.(map[string]any)
		_, secondIsMap := second.(map[string]any)
		return key == other && firstIsMap == secondIsMap
	}
	if _, isObject := objectKeyOf(second); isObject {
		return false
	}
	if a, ok := first.(float64); ok {
		b, ok := second.(float64)
		return ok && (a == b || (a != a && b != b))
	}
	if first == nil || second == nil {
		return first == nil && second == nil
	}
	if !reflect.TypeOf(first).Comparable() || !reflect.TypeOf(second).Comparable() {
		return false
	}
	return first == second
}

// child gives a map's value for a key, or nil for anything else.
func child(value any, key string) any {
	return asMap(value)[key]
}

// has reports whether a value is a map with the key, a null value included.
func has(value any, key string) bool {
	_, found := asMap(value)[key]
	return found
}

// merged copies each map's keys onto a new map, in order, so a later one wins. Anything that is not a map is passed over.
func merged(sources ...any) map[string]any {
	result := map[string]any{}
	for _, source := range sources {
		for key, value := range asMap(source) {
			result[key] = value
		}
	}
	return result
}

// textOf gives a value as text that two values share when same calls them the same, so a repeat in
// a long list is found in one pass over it. A value nested deeper than maxValueDepth is written as
// "deep" from there, so two such values count as the same: a repeat is reported rather than missed,
// and no value, however it was built, can make the walk run out of stack.
func textOf(value any) string {
	var out strings.Builder
	writeText(&out, value, 0)
	return out.String()
}

func writeText(out *strings.Builder, value any, depth int) {
	if depth > maxValueDepth {
		out.WriteString("deep")
		return
	}
	switch v := value.(type) {
	case []any:
		out.WriteByte('[')
		for index, item := range v {
			if index > 0 {
				out.WriteByte(',')
			}
			writeText(out, item, depth+1)
		}
		out.WriteByte(']')
	case map[string]any:
		out.WriteByte('{')
		for index, key := range sortedKeys(v) {
			if index > 0 {
				out.WriteByte(',')
			}
			out.WriteString(quote(key))
			out.WriteByte(':')
			writeText(out, v[key], depth+1)
		}
		out.WriteByte('}')
	case string:
		out.WriteString(quote(v))
	case nil:
		out.WriteString("null")
	default:
		if n, ok := number(value); ok {
			out.WriteString(numberText(n))
			return
		}
		out.WriteString(stringify(value))
	}
}
