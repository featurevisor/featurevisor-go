package featurevisor

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var portableTimestamp = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$`)

// portableSpaces are JavaScript's whitespace and line terminators, for \s.
const portableSpaces = `\t\n\x{0B}\f\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// portableNotSpaces is everything else, for \S inside a class.
const portableNotSpaces = `\x{0}-\x{8}\x{E}-\x{1F}\x{21}-\x{9F}\x{A1}-\x{167F}\x{1681}-\x{1FFF}\x{200B}-\x{2027}\x{202A}-\x{202E}\x{2030}-\x{205E}\x{2060}-\x{2FFF}\x{3001}-\x{FEFE}\x{FF00}-\x{10FFFF}`

// normalizePortableRegex writes a portable pattern in RE2's syntax, meaning
// what it means in JavaScript with the same flags: \d and \w are ASCII, \s is
// JavaScript's whitespace, and without s a dot refuses only JavaScript's line
// terminators, where RE2's takes \r, U+2028 and U+2029. RE2 already ends $ at
// the end of the text.
func normalizePortableRegex(pattern string, flags string) string {
	dotAll := strings.ContainsRune(flags, 's')
	inside := map[byte]string{'d': "0-9", 'D': `\x{0}-\x{2F}\x{3A}-\x{10FFFF}`, 'w': "A-Za-z0-9_", 'W': `\x{0}-\x{2F}\x{3A}-\x{40}\x{5B}-\x{5E}\x{60}\x{7B}-\x{10FFFF}`, 's': portableSpaces, 'S': portableNotSpaces}
	outside := map[byte]string{'d': "[0-9]", 'D': "[^0-9]", 'w': "(?-i:[A-Za-z0-9_])", 'W': "(?-i:[^A-Za-z0-9_])", 's': "[" + portableSpaces + "]", 'S': "[^" + portableSpaces + "]"}
	var result strings.Builder
	result.Grow(len(pattern))
	inClass := false
	for index := 0; index < len(pattern); index++ {
		char := pattern[index]
		if char == '\\' && index+1 < len(pattern) {
			index++
			code := pattern[index]
			replacement := outside[code]
			if inClass {
				replacement = inside[code]
			}
			if replacement == "" {
				result.WriteByte('\\')
				result.WriteByte(code)
			} else {
				result.WriteString(replacement)
			}
			continue
		}
		if char == '[' && !inClass {
			inClass = true
		} else if char == ']' && inClass {
			inClass = false
		} else if char == '.' && !inClass && !dotAll {
			result.WriteString(`[^\n\r\x{2028}\x{2029}]`)
			continue
		}
		result.WriteByte(char)
	}
	return result.String()
}

// ParsePortableTimestamp reads a portable timestamp, as "before", "after" and a
// schema's format "date-time" read it, to the millisecond: years 0001 to 9999,
// offsets up to 14 hours, and fractions up to nine digits.
func ParsePortableTimestamp(value interface{}) (time.Time, bool) {
	return parsePortableDate(value)
}

// parseConditionDate reads a date as "before" and "after" do, a date alone,
// such as 2026-12-24, being midnight UTC of that day.
func parseConditionDate(value interface{}) (time.Time, bool) {
	if text, isText := value.(string); isText && len(text) == 10 {
		value = text + "T00:00:00Z"
	}
	return parsePortableDate(value)
}

func parsePortableDate(value interface{}) (time.Time, bool) {
	var parsed time.Time
	switch v := value.(type) {
	case time.Time:
		_, offset := v.Zone()
		if v.Year() < 1 || v.Year() > 9999 || offset < -14*3600 || offset > 14*3600 {
			return time.Time{}, false
		}
		parsed = v
	case string:
		if !portableTimestamp.MatchString(v) {
			return time.Time{}, false
		}
		if v[:4] == "0000" {
			return time.Time{}, false
		}
		if len(v) >= 6 && v[len(v)-1] != 'Z' {
			hour, _ := strconv.Atoi(v[len(v)-5 : len(v)-3])
			minute, _ := strconv.Atoi(v[len(v)-2:])
			if hour > 14 || minute > 59 || (hour == 14 && minute != 0) {
				return time.Time{}, false
			}
		}
		var err error
		parsed, err = time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	parsed = parsed.UTC().Truncate(time.Millisecond)
	if parsed.Year() < 1 || parsed.Year() > 9999 {
		return time.Time{}, false
	}
	return parsed, true
}

func numericValue(value interface{}) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case float32:
		return float64(v), true
	case float64:
		return v, true
	default:
		return 0, false
	}
}

func primitiveSliceValues(value interface{}) ([]interface{}, bool) {
	reflected, ok := conditionArray(value)
	if !ok {
		return nil, false
	}

	values := make([]interface{}, reflected.Len())
	for index := 0; index < reflected.Len(); index++ {
		item := reflected.Index(index).Interface()
		if !isConditionPrimitive(item) {
			return nil, false
		}
		values[index] = item
	}

	return values, true
}

func strictPrimitiveEqual(left interface{}, right interface{}) bool {
	if left == nil || right == nil {
		return conditionValueIsNull(left) && conditionValueIsNull(right)
	}
	if leftNumber, ok := numericValue(left); ok {
		rightNumber, rightIsNumber := numericValue(right)
		return rightIsNumber && leftNumber == rightNumber
	}
	switch leftValue := left.(type) {
	case string:
		rightValue, ok := right.(string)
		return ok && leftValue == rightValue
	case bool:
		rightValue, ok := right.(bool)
		return ok && leftValue == rightValue
	}
	return conditionValueIsNull(left) && conditionValueIsNull(right)
}

func isConditionPrimitive(value interface{}) bool {
	if value == nil {
		return true
	}
	if _, ok := value.(string); ok {
		return true
	}
	if _, ok := value.(bool); ok {
		return true
	}
	if _, ok := numericValue(value); ok {
		return true
	}
	return conditionValueIsNull(value)
}

func conditionValueIsEmpty(value interface{}) (bool, bool) {
	if value == nil {
		return false, false
	}
	if stringValue, ok := value.(string); ok {
		return len(stringValue) == 0, true
	}

	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Array:
		return reflected.Len() == 0, true
	case reflect.Slice:
		if reflected.IsNil() {
			return false, false
		}
		return reflected.Len() == 0, true
	case reflect.Map:
		if reflected.Type().Key().Kind() == reflect.String && !reflected.IsNil() {
			return reflected.Len() == 0, true
		}
	}

	return false, false
}

func conditionValueIsNull(value interface{}) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Slice, reflect.Map, reflect.Ptr, reflect.Interface:
		return reflected.IsNil()
	}
	return false
}

type getRegex func(regexString string, regexFlags string) *regexp.Regexp

// readContext reads an attribute from the context, with dots into objects, and
// says whether it is there, so one walk tells a missing attribute from null.
func readContext(context map[string]interface{}, path string) (interface{}, bool) {
	for {
		dot := strings.IndexByte(path, '.')
		if dot < 0 {
			value, exists := context[path]
			return value, exists
		}
		next, exists := context[path[:dot]]
		if !exists {
			return nil, false
		}
		object, isObject := next.(map[string]interface{})
		if !isObject {
			return nil, false
		}
		context, path = object, path[dot+1:]
	}
}

// pathExists checks if a path exists in a context object
func pathExists(obj map[string]interface{}, path string) bool {
	_, exists := readContext(obj, path)
	return exists
}

// getValueFromContext extracts a value from a context object using a dot-separated path
func getValueFromContext(obj map[string]interface{}, path string) interface{} {
	value, _ := readContext(obj, path)
	return value
}

// conditionIsMatched checks if a condition is matched given a context
func conditionIsMatched(
	condition PlainCondition,
	context Context,
	getRegex getRegex,
) bool {
	value, exists := readContext(context, string(condition.Attribute))
	return valueIsMatched(value, exists, condition.Operator, condition.Value, condition.RegexFlags, getRegex)
}

// Operators that match when only the other side of a comparison is missing.
func negativeOperator(operator Operator) bool {
	switch operator {
	case OperatorNotEquals, OperatorNotIn, OperatorNotIncludes, OperatorNotIncludesAny, OperatorNotContains, OperatorSemverNotEquals:
		return true
	}
	return false
}

// readsAreMatched compares two reads, the left side and what valueFrom reads.
// A missing side follows one safe rule: no operator matches a missing left
// side, and with only the other side missing, each negative operator matches as
// the complement of its positive one. Patterns are never read, and operators
// that take no value never compare with a read.
func readsAreMatched(value interface{}, present bool, other interface{}, otherPresent bool, operator Operator) bool {
	if !present {
		return false
	}
	switch operator {
	case OperatorMatches, OperatorNotMatches, OperatorExists, OperatorNotExists, OperatorIsNull, OperatorNotNull, OperatorEmpty, OperatorNotEmpty:
		return false
	}
	if !otherPresent {
		return negativeOperator(operator)
	}
	// Patterns returned above, so no regular expression is asked for.
	compared := ConditionValue(other)
	return valueIsMatched(value, true, operator, &compared, nil, nil)
}

// valueIsMatched compares what a comparison read, which exists when it is
// there, null included, with its operator and value. Shared by attributes,
// evaluated variables, a package's reads and two reads compared.
func valueIsMatched(
	contextValueFromPath interface{},
	attributeExists bool,
	operator Operator,
	conditionValue *ConditionValue,
	regexFlags *string,
	getRegex getRegex,
) bool {
	if operator == OperatorIsNull {
		return attributeExists && conditionValueIsNull(contextValueFromPath)
	}
	if operator == OperatorNotNull {
		return attributeExists && !conditionValueIsNull(contextValueFromPath)
	}
	if operator == OperatorEmpty || operator == OperatorNotEmpty {
		isEmpty, supported := conditionValueIsEmpty(contextValueFromPath)
		if !attributeExists || !supported {
			return false
		}
		if operator == OperatorEmpty {
			return isEmpty
		}
		return !isEmpty
	}

	// Handle nil values
	if conditionValue == nil {
		if operator == OperatorExists {
			return attributeExists
		} else if operator == OperatorNotExists {
			return !attributeExists
		}
		return false
	}

	value := *conditionValue

	if operator == OperatorIncludesAny || operator == OperatorNotIncludesAny {
		actual, actualOK := conditionArray(contextValueFromPath)
		candidates, candidatesOK := conditionArray(value)
		if !attributeExists || !actualOK || !candidatesOK {
			return false
		}
		for index := 0; index < candidates.Len(); index++ {
			if !isConditionPrimitive(candidates.Index(index).Interface()) {
				return false
			}
		}
		for index := 0; index < candidates.Len(); index++ {
			candidate := candidates.Index(index).Interface()
			for item := 0; item < actual.Len(); item++ {
				if strictPrimitiveEqual(actual.Index(item).Interface(), candidate) {
					return operator == OperatorIncludesAny
				}
			}
		}
		return operator == OperatorNotIncludesAny
	}

	// equals / notEquals
	if operator == OperatorEquals {
		return attributeExists && strictPrimitiveEqual(contextValueFromPath, value)
	} else if operator == OperatorNotEquals {
		return !attributeExists || !strictPrimitiveEqual(contextValueFromPath, value)
	}

	// before / after (date comparisons)
	if operator == OperatorBefore || operator == OperatorAfter {
		dateInContext, contextOK := parseConditionDate(contextValueFromPath)
		dateInCondition, conditionOK := parseConditionDate(value)
		if !contextOK || !conditionOK {
			return false
		}

		if operator == OperatorBefore {
			return dateInContext.Before(dateInCondition)
		} else {
			return dateInContext.After(dateInCondition)
		}
	}

	// in / notIn (where condition value is an array)
	if valueArray, ok := primitiveSliceValues(value); ok {
		_, isString := contextValueFromPath.(string)
		_, isNumber := numericValue(contextValueFromPath)
		if !attributeExists || (!isString && !isNumber && !conditionValueIsNull(contextValueFromPath)) {
			return false
		}
		matched := false
		for _, item := range valueArray {
			if strictPrimitiveEqual(item, contextValueFromPath) {
				matched = true
				break
			}
		}
		if operator == OperatorIn {
			return matched
		} else if operator == OperatorNotIn {
			return !matched
		}
	}

	// String operations
	if contextValueStr, ok := contextValueFromPath.(string); ok {
		if valueStr, ok := value.(string); ok {
			switch operator {
			case OperatorContains:
				return strings.Contains(contextValueStr, valueStr)
			case OperatorNotContains:
				return !strings.Contains(contextValueStr, valueStr)
			case OperatorStartsWith:
				return strings.HasPrefix(contextValueStr, valueStr)
			case OperatorEndsWith:
				return strings.HasSuffix(contextValueStr, valueStr)
			case OperatorSemverEquals:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result == 0
			case OperatorSemverNotEquals:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result != 0
			case OperatorSemverGreaterThan:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result == 1
			case OperatorSemverGreaterThanOrEquals:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result >= 0
			case OperatorSemverLessThan:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result == -1
			case OperatorSemverLessThanOrEquals:
				result, err := compareVersions(contextValueStr, valueStr)
				if err != nil {
					panic(err)
				}
				return result <= 0
			case OperatorMatches:
				flags := ""
				if regexFlags != nil {
					flags = *regexFlags
				}
				regex := getRegex(valueStr, flags)
				return regex.MatchString(contextValueStr)
			case OperatorNotMatches:
				flags := ""
				if regexFlags != nil {
					flags = *regexFlags
				}
				regex := getRegex(valueStr, flags)
				return !regex.MatchString(contextValueStr)
			}
		}
	}

	// Numeric operations use the same cross-number comparison for every native Go number type.
	if contextValueNumber, contextIsNumber := numericValue(contextValueFromPath); contextIsNumber {
		if conditionValueNumber, conditionIsNumber := numericValue(value); conditionIsNumber {
			switch operator {
			case OperatorGreaterThan:
				return contextValueNumber > conditionValueNumber
			case OperatorGreaterThanOrEquals:
				return contextValueNumber >= conditionValueNumber
			case OperatorLessThan:
				return contextValueNumber < conditionValueNumber
			case OperatorLessThanOrEquals:
				return contextValueNumber <= conditionValueNumber
			}
		}
	}

	// exists / notExists
	if operator == OperatorExists {
		return attributeExists
	} else if operator == OperatorNotExists {
		return !attributeExists
	}

	// includes / notIncludes (where context value is an array)
	if contextValueArray, ok := primitiveSliceValues(contextValueFromPath); ok {
		if isConditionPrimitive(value) {
			switch operator {
			case OperatorIncludes:
				for _, item := range contextValueArray {
					if strictPrimitiveEqual(item, value) {
						return true
					}
				}
				return false
			case OperatorNotIncludes:
				for _, item := range contextValueArray {
					if strictPrimitiveEqual(item, value) {
						return false
					}
				}
				return true
			}
		}
	}

	return false
}

func conditionArray(value interface{}) (reflect.Value, bool) {
	if value == nil {
		return reflect.Value{}, false
	}
	array := reflect.ValueOf(value)
	if array.Kind() == reflect.Array {
		return array, true
	}
	return array, array.Kind() == reflect.Slice && !array.IsNil()
}
