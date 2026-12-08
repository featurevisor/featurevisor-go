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
	switch value := conditions.(type) {
	case []interface{}:
		for _, child := range value {
			if found := findUnsupportedCondition(child, readers); found != "" {
				return found
			}
		}
		return ""
	case map[string]interface{}:
		return unsupportedComparison(value, readers)
	case nil, string, bool, float64, invalidSelector, nullSelector:
		return ""
	// Conditions built from Go types cannot carry an unknown key or a valueFrom,
	// so only their operators and the conditions they hold are checked.
	case PlainCondition:
		if !knownOperator(string(value.Operator)) {
			return "operator " + string(value.Operator)
		}
		return ""
	case AndCondition:
		return unsupportedInConditions(value.And, readers)
	case OrCondition:
		return unsupportedInConditions(value.Or, readers)
	case NotCondition:
		return findUnsupportedCondition(value.Not, readers)
	case []Condition:
		return unsupportedInConditions(value, readers)
	}
	// Conditions built in code, such as a PlainCondition, are read as JSON writes them.
	switch reflect.ValueOf(conditions).Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		converted := expressionValue(conditions)
		switch converted.(type) {
		case []interface{}, map[string]interface{}:
			return findUnsupportedCondition(converted, readers)
		}
	}
	return ""
}

// unsupportedInConditions checks a typed list without boxing it again.
func unsupportedInConditions(conditions []Condition, readers map[string]ConditionReader) string {
	for _, child := range conditions {
		if found := findUnsupportedCondition(child, readers); found != "" {
			return found
		}
	}
	return ""
}

func unsupportedComparison(record map[string]interface{}, readers map[string]ConditionReader) string {
	group := ""
	if _, found := record["and"]; found {
		group = "and"
	} else if _, found := record["or"]; found {
		group = "or"
	} else if _, found := record["not"]; found {
		group = "not"
	}
	if group != "" {
		if other, unknown := unknownKey(record, noKey, group); unknown {
			return "key " + other
		}
		return findUnsupportedCondition(record[group], readers)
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
		if own = readerKey(record, readers); own == "" {
			return "comparison " + recordKeys(record)
		}
		known = readerComparisonKey
	}
	if other, unknown := unknownKey(record, known, own); unknown {
		return "key " + other
	}
	if operator, isText := record["operator"].(string); isText && !knownOperator(operator) {
		return "operator " + operator
	}
	from, found := record["valueFrom"]
	if !found {
		return ""
	}
	source, _ := from.(map[string]interface{})
	if !sourceIsKnown(source, readers) {
		return "valueFrom " + recordKeys(source)
	}
	return ""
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
