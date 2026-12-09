package featurevisor

import (
	"reflect"
	"sort"
	"strings"
)

// Conditions this SDK can read. A comparison of a kind, with an operator, or
// with a key it does not know was written for a newer release. Matching it
// anyway would answer without that part, and `not` around such an answer would
// match everyone, so its whole conditions block does not match instead, as
// unparseable conditions do.
//
// Only shapes a newer release could write count. Segment keys, "*" and values
// that are not objects keep the answers they have always had.

// knownOperator says whether the condition engine compares with this operator.
func knownOperator(operator string) bool {
	switch Operator(operator) {
	case OperatorEquals, OperatorNotEquals, OperatorExists, OperatorNotExists, OperatorIsNull, OperatorNotNull,
		OperatorEmpty, OperatorNotEmpty, OperatorGreaterThan, OperatorGreaterThanOrEquals, OperatorLessThan,
		OperatorLessThanOrEquals, OperatorContains, OperatorNotContains, OperatorStartsWith, OperatorEndsWith,
		OperatorSemverEquals, OperatorSemverNotEquals, OperatorSemverGreaterThan, OperatorSemverGreaterThanOrEquals,
		OperatorSemverLessThan, OperatorSemverLessThanOrEquals, OperatorBefore, OperatorAfter, OperatorIncludes,
		OperatorNotIncludes, OperatorIncludesAny, OperatorNotIncludesAny, OperatorMatches, OperatorNotMatches,
		OperatorIn, OperatorNotIn:
		return true
	}
	return false
}

// The keys each kind of comparison may have.
func attributeComparisonKey(key string) bool {
	switch key {
	case "attribute", "operator", "value", "valueFrom", "regexFlags":
		return true
	}
	return false
}

func variableComparisonKey(key string) bool {
	switch key {
	case "variable", "feature", "path", "operator", "value", "valueFrom", "regexFlags":
		return true
	}
	return false
}

func featureComparisonKey(key string) bool {
	switch key {
	case "feature", "enabled", "variation":
		return true
	}
	return false
}

// A package's reads, such as "input", take these beside their own key.
func readerComparisonKey(key string) bool {
	switch key {
	case "operator", "value", "valueFrom", "regexFlags":
		return true
	}
	return false
}

func noKey(string) bool { return false }

// unknownKey returns the first own key of a record, in sorted order, that
// known does not list, besides own, or "" when known lists them all.
func unknownKey(record map[string]interface{}, known func(string) bool, own string) (string, bool) {
	found, unknown := "", false
	for key := range record {
		if key != own && !known(key) && (!unknown || key < found) {
			found, unknown = key, true
		}
	}
	return found, unknown
}

// readerKey returns the first key of a record, in sorted order, naming one of
// a package's readers.
func readerKey(record map[string]interface{}, readers map[string]ConditionReader) string {
	found := ""
	if len(readers) == 0 {
		return found
	}
	for key := range record {
		if readers[key] != nil && (found == "" || key < found) {
			found = key
		}
	}
	return found
}

// recordKeys lists a record's keys for a diagnostic.
func recordKeys(record map[string]interface{}) string {
	keys := make([]string, 0, len(record))
	for key := range record {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// findUnsupportedCondition returns the first construct in conditions this SDK
// does not know, described for a diagnostic, or "" when it knows them all.
// readers are the package reads a caller answers.
func findUnsupportedCondition(conditions interface{}, readers map[string]ConditionReader) string {
	found, _ := checkConditions(conditions, readers)
	return found
}

// checkConditions is findUnsupportedCondition, also saying, when it finds
// nothing, whether the conditions read attributes alone and so need no
// dependency session, so a segment works both out in one walk when it is first
// read. Text, such as a segment's key, and groups built from Go types say no.
func checkConditions(conditions interface{}, readers map[string]ConditionReader) (string, bool) {
	c := newConditionsCheck(readers)
	return c.check(conditions)
}

// conditionsCheck is one walk of the unknown check, with the package's readers.
type conditionsCheck struct {
	readers map[string]ConditionReader
	// reader is the key of a package's only reader, such as "input", whose
	// comparisons the common comparison's lookups answer too, or "" when there
	// are none, several, or one named as a key of the conditions themselves.
	reader string
}

func newConditionsCheck(readers map[string]ConditionReader) conditionsCheck {
	c := conditionsCheck{readers: readers}
	if len(readers) == 1 {
		for name, reader := range readers {
			if reader != nil && !conditionsKey(name) {
				c.reader = name
			}
		}
	}
	return c
}

// conditionsKey says whether a key means something in conditions besides a
// reader's, as a group, a kind or a key a comparison takes.
func conditionsKey(key string) bool {
	switch key {
	case "and", "or", "not", "attribute", "variable", "feature", "operator", "value", "valueFrom", "regexFlags":
		return true
	}
	return false
}

func (c *conditionsCheck) check(conditions interface{}) (string, bool) {
	switch value := conditions.(type) {
	case []interface{}:
		attributesOnly := true
		for _, child := range value {
			found, childAttributesOnly := c.check(child)
			if found != "" {
				return found, false
			}
			attributesOnly = attributesOnly && childAttributesOnly
		}
		return "", attributesOnly
	case map[string]interface{}:
		return c.comparison(value)
	case nil, string, bool, float64, invalidSelector, nullSelector:
		return "", false
	// Conditions built from Go types cannot carry an unknown key or a valueFrom,
	// so only their operators and the conditions they hold are checked.
	case PlainCondition:
		if !knownOperator(string(value.Operator)) {
			return "operator " + string(value.Operator), false
		}
		return "", true
	case AndCondition:
		return c.typed(value.And), false
	case OrCondition:
		return c.typed(value.Or), false
	case NotCondition:
		found, _ := c.check(value.Not)
		return found, false
	case []Condition:
		return c.typed(value), false
	}
	// Conditions built in code, such as a PlainCondition, are read as JSON writes them.
	switch reflect.ValueOf(conditions).Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		converted := expressionValue(conditions)
		switch converted.(type) {
		case []interface{}, map[string]interface{}:
			found, _ := c.check(converted)
			return found, false
		}
	}
	return "", false
}

// typed checks a typed list without boxing it again.
func (c *conditionsCheck) typed(conditions []Condition) string {
	for _, child := range conditions {
		if found, _ := c.check(child); found != "" {
			return found
		}
	}
	return ""
}

// comparison checks one object of conditions: a comparison or a group. Nearly
// every one compares an attribute, or a package's only reader's read, using
// only the keys a comparison takes, which a lookup per key tells, with no walk
// over its keys and no probing for a group or another kind first.
func (c *conditionsCheck) comparison(record map[string]interface{}) (string, bool) {
	_, isAttribute := record["attribute"]
	own := isAttribute
	if !own && c.reader != "" {
		_, own = record[c.reader]
	}
	if own && len(record) <= 5 {
		operator, hasOperator := record["operator"]
		_, hasValue := record["value"]
		keys := 1 + oneIf(hasOperator) + oneIf(hasValue)
		var from interface{}
		hasFrom := false
		// valueFrom and regexFlags are looked up only when other keys remain.
		if keys < len(record) {
			var hasFlags bool
			from, hasFrom = record["valueFrom"]
			_, hasFlags = record["regexFlags"]
			keys += oneIf(hasFrom) + oneIf(hasFlags)
		}
		if keys == len(record) {
			if text, isText := operator.(string); isText && !knownOperator(text) {
				return "operator " + text, false
			}
			if !hasFrom {
				return "", isAttribute
			}
			source, _ := from.(map[string]interface{})
			if !sourceIsKnown(source, c.readers) {
				return "valueFrom " + recordKeys(source), false
			}
			// Only an attribute compared with another attribute needs no dependency session.
			return "", isAttribute && readsAttribute(from)
		}
		// A key the comparison does not take, which the full check below names.
	}
	return c.object(record)
}

func oneIf(present bool) int {
	if present {
		return 1
	}
	return 0
}

// object is the full check of one object of conditions, which probes for a
// group, then a kind, then walks its keys for the first unknown one.
// comparison's lookups answer the same for a comparison holding only its own
// keys.
func (c *conditionsCheck) object(record map[string]interface{}) (string, bool) {
	group := ""
	if _, found := record["and"]; found {
		group = "and"
	} else if _, found := record["or"]; found {
		group = "or"
	} else if _, found := record["not"]; found {
		group = "not"
	}
	if group != "" {
		if len(record) > 1 {
			if other, unknown := unknownKey(record, noKey, group); unknown {
				return "key " + other, false
			}
		}
		return c.check(record[group])
	}
	// The kind is the first of attribute, variable and feature, so {feature, variable} is a variable comparison.
	_, isAttribute := record["attribute"]
	_, isVariable := record["variable"]
	_, isFeature := record["feature"]
	var known func(string) bool
	own := ""
	switch {
	case isAttribute:
		known = attributeComparisonKey
	case isVariable:
		known = variableComparisonKey
	case isFeature:
		known = featureComparisonKey
	default:
		if own = readerKey(record, c.readers); own == "" {
			return "comparison " + recordKeys(record), false
		}
		known = readerComparisonKey
	}
	if other, unknown := unknownKey(record, known, own); unknown {
		return "key " + other, false
	}
	if operator, isText := record["operator"].(string); isText && !knownOperator(operator) {
		return "operator " + operator, false
	}
	from, found := record["valueFrom"]
	if !found {
		return "", isAttribute
	}
	source, _ := from.(map[string]interface{})
	if !sourceIsKnown(source, c.readers) {
		return "valueFrom " + recordKeys(source), false
	}
	// Only an attribute compared with another attribute needs no dependency session.
	return "", isAttribute && readsAttribute(from)
}

// sourceIsKnown says whether a valueFrom names one source this SDK or a
// package's reader reads, as text, with only that source's keys. The source
// is the first of feature, attribute and variable, so {feature, variable}
// reads a feature's variable, or else a reader's key.
func sourceIsKnown(source map[string]interface{}, readers map[string]ConditionReader) bool {
	kind := ""
	if _, found := source["feature"]; found {
		kind = "feature"
	} else if _, found := source["attribute"]; found {
		kind = "attribute"
	} else if _, found := source["variable"]; found {
		kind = "variable"
	} else if kind = readerKey(source, readers); kind == "" {
		return false
	}
	if _, isText := source[kind].(string); !isText {
		return false
	}
	for key := range source {
		switch kind {
		case "feature":
			if key != "feature" && key != "variable" && key != "path" {
				return false
			}
		case "variable":
			if key != "variable" && key != "path" {
				return false
			}
		default:
			// An attribute and a reader's key take nothing beside them.
			if key != kind {
				return false
			}
		}
	}
	// A feature's source always names its variable.
	if kind == "feature" {
		_, isText := source["variable"].(string)
		return isText
	}
	return true
}

// unsupportedDiagnostic is the warning for conditions with a construct this SDK does not know.
func unsupportedDiagnostic(entityType, entityKey, construct, featurevisorVersion string) FeaturevisorDiagnostic {
	details := map[string]interface{}{"entityType": entityType, "construct": construct}
	if entityKey != "" {
		details["entityKey"] = entityKey
	}
	if featurevisorVersion != "" {
		details["featurevisorVersion"] = featurevisorVersion
	}
	return FeaturevisorDiagnostic{
		Level:   LogLevelWarn,
		Code:    "condition_unsupported",
		Message: "Conditions with " + construct + " are newer than this SDK, so they do not match",
		Details: details,
	}
}
