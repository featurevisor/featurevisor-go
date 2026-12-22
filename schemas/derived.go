package schemas

import "math"

// nonNullBranch gives the branch a nullable field's rules come from: a oneOf whose other branches
// only allow null, such as oneOf: [{type: string, maxLength: 40}, {const: null}], for the value given.
func nonNullBranch(object node, resolve resolver, at any) node {
	branches, isList := asList(object["oneOf"])
	if !isList {
		return object
	}
	rules := []node{}
	for _, branch := range branches {
		resolved := resolveNodeAt(branch, resolve, at)
		if resolved == nil {
			continue
		}
		if constant, found := resolved["const"]; found && constant == nil {
			continue
		}
		rules = append(rules, resolved)
	}
	if len(rules) == 1 {
		return rules[0]
	}
	return nil
}

// nullableOf gives the branch that holds the rules of a nullable node, or nil for a node that is not one.
func nullableOf(object node, resolve resolver) node {
	if _, isList := asList(object["oneOf"]); !isList {
		return nil
	}
	return nonNullBranch(object, resolve, nil)
}

// rulesOf gives the node a field's rules are read from: what it references, and a nullable one's other branch.
func rulesOf(value any, resolve resolver) node {
	resolved := resolveNode(value, resolve)
	if resolved == nil {
		return nil
	}
	return nonNullBranch(resolved, resolve, nil)
}

func isObjectNode(object node) bool {
	if object == nil {
		return false
	}
	return object["type"] == "object" || (!truthy(object["type"]) && asMap(object["properties"]) != nil)
}

// takesNull reports whether a node takes null: a const null, an enum listing it, or a oneOf branch that does.
func takesNull(value any, resolve resolver, seen map[uintptr]bool) bool {
	resolved := resolveNode(value, resolve)
	if resolved == nil || seen[identity(resolved)] {
		return false
	}
	seen[identity(resolved)] = true
	if constant, found := resolved["const"]; found {
		return constant == nil
	}
	if options, ok := asList(resolved["enum"]); ok {
		for _, option := range options {
			if option == nil {
				return true
			}
		}
		return false
	}
	branches, _ := asList(resolved["oneOf"])
	for _, branch := range branches {
		if takesNull(branch, resolve, seen) {
			return true
		}
	}
	return false
}

// isBox reports whether choices are a box to tick: booleans, null aside, with one answer, such as const
// true for accepting terms. Two answers, true and false, are a yes or no question, which no unticked box can answer.
func isBox(values []any, listed bool) bool {
	if !listed {
		return false
	}
	some := false
	for _, value := range values {
		if _, isBool := value.(bool); isBool {
			some = true
		} else if value != nil {
			return false
		}
	}
	if !some {
		return false
	}
	hasTrue, hasFalse := false, false
	for _, value := range values {
		hasTrue = hasTrue || value == true
		hasFalse = hasFalse || value == false
	}
	return !hasTrue || !hasFalse
}

// emptyFails reports whether an input left empty fails a field's rules, as required tells a browser.
// An unchecked box reads as false and a required list with nothing chosen as an empty one, so each
// passes unless its rules say otherwise.
func emptyFails(rules node, resolve resolver) bool {
	if rules["type"] == "array" {
		minItems, _ := number(rules["minItems"])
		return minItems > 0
	}
	values, listed := valuesOf(rules, resolve)
	if !listed {
		return rules["type"] != "boolean"
	}
	if !isBox(values, listed) {
		return true
	}
	for _, value := range values {
		if value == false {
			return false
		}
	}
	return true
}

func intPointer(value any) *int {
	if n, ok := number(value); ok {
		integer := int(n)
		return &integer
	}
	return nil
}

func floatPointer(value float64) *float64 { return &value }

// rangeOf gives a number's min, max and step. An integer above an exclusive bound starts at the next
// one, and a multiple at the next multiple, since a browser counts steps from min. A decimal has no
// next value, so its exclusive bound stays.
func rangeOf(rules node) (min *float64, max *float64, step *float64) {
	bounds := numbersOf(rules)
	integer := rules["type"] == "integer"
	if !bounds.exclusiveMinimum.set && !bounds.exclusiveMaximum.set && !(bounds.multipleOf.set && bounds.multipleOf.value != 0) && !integer {
		if bounds.minimum.set {
			min = floatPointer(bounds.minimum.value)
		}
		if bounds.maximum.set {
			max = floatPointer(bounds.maximum.value)
		}
		return min, max, nil
	}
	if integer {
		multiple := 1.0
		if bounds.multipleOf.set && bounds.multipleOf.value != 0 {
			multiple = bounds.multipleOf.value
		}
		step = &multiple
	}
	limit := func(bound optional, exclusive optional, round func(float64) float64, towards float64) *float64 {
		limits := []float64{}
		if bound.set {
			limits = append(limits, bound.value)
		}
		if exclusive.set {
			next := exclusive.value
			if integer && next == math.Trunc(next) {
				next += towards
			}
			limits = append(limits, next)
		}
		if len(limits) == 0 {
			return nil
		}
		tightest := limits[0]
		for _, each := range limits[1:] {
			if (towards == 1 && each > tightest) || (towards == -1 && each < tightest) {
				tightest = each
			}
		}
		if step != nil {
			// Adding zero turns the -0 that rounding up a negative can give into 0.
			tightest = round(tightest / *step)**step + 0
		}
		return &tightest
	}
	return limit(bounds.minimum, bounds.exclusiveMinimum, math.Ceil, 1), limit(bounds.maximum, bounds.exclusiveMaximum, math.Floor, -1), step
}

func constraintsOf(value any, required bool, resolve resolver) FieldConstraints {
	constraints := FieldConstraints{}
	resolved := resolveNode(value, resolve)
	var rules node
	if resolved != nil {
		rules = nonNullBranch(resolved, resolve, nil)
	}
	if required && !takesNull(resolved, resolve, map[uintptr]bool{}) && (rules == nil || emptyFails(rules, resolve)) {
		constraints.Required = true
	}
	if rules == nil {
		return constraints
	}
	switch rules["type"] {
	case "string":
		if _, found := numberKeyword(rules, "minLength"); found {
			constraints.MinLength = intPointer(rules["minLength"])
		}
		if _, found := numberKeyword(rules, "maxLength"); found {
			constraints.MaxLength = intPointer(rules["maxLength"])
		}
	case "integer", "number":
		constraints.Min, constraints.Max, constraints.Step = rangeOf(rules)
	case "array":
		constraints.Multiple = true
		if _, found := numberKeyword(rules, "minItems"); found {
			constraints.MinItems = intPointer(rules["minItems"])
		}
		if _, found := numberKeyword(rules, "maxItems"); found {
			constraints.MaxItems = intPointer(rules["maxItems"])
		}
	}
	return constraints
}

// along gives the nodes on the way with one more, so a walk stops only at a node that comes back to
// itself, while a schema used by two fields, such as an address, is walked for each.
func along(chain []uintptr, object node) []uintptr {
	return append(append(make([]uintptr, 0, len(chain)+1), chain...), identity(object))
}

// onWay reports whether a node is one of the nodes on the way.
func onWay(chain []uintptr, object node) bool {
	address := identity(object)
	for _, earlier := range chain {
		if earlier == address {
			return true
		}
	}
	return false
}

// byPath gives what read finds for each field of an object by dot path, nested objects included and lists left to their rows' handles.
func byPath[T any](value any, resolve resolver, read func(property any, required bool) (T, bool)) map[string]T {
	result := map[string]T{}
	var collect func(object node, prefix string, chain []uintptr)
	collect = func(object node, prefix string, chain []uintptr) {
		properties := asMap(object["properties"])
		if properties == nil {
			return
		}
		chain = along(chain, object)
		required, _ := asList(object["required"])
		for key, property := range properties {
			// A key a path would read otherwise is quoted, as a handle's path writes it.
			path := joinKey(prefix, key)
			isRequired := false
			for _, name := range required {
				isRequired = isRequired || name == key
			}
			if found, ok := read(property, isRequired); ok {
				result[path] = found
			}
			if each := rulesOf(property, resolve); isObjectNode(each) && !onWay(chain, each) {
				collect(each, path, chain)
			}
		}
	}
	if resolved := rulesOf(value, resolve); isObjectNode(resolved) {
		collect(resolved, "", nil)
	}
	return result
}

// fieldConstraintsOf gives an object's fields' constraints by dot path.
func fieldConstraintsOf(value any, resolve resolver) map[string]FieldConstraints {
	return byPath(value, resolve, func(property any, required bool) (FieldConstraints, bool) {
		return constraintsOf(property, required, resolve), true
	})
}

// choicesOf gives a node's choices in the order its rules list them, each as its value with what the schema says about it.
// chain holds the nodes on the way, so a loop stops while two branches naming one schema both count.
func choicesOf(value any, resolve resolver, branch bool, chain []uintptr) ([]Option, bool) {
	resolved := resolveNode(value, resolve)
	if resolved == nil || onWay(chain, resolved) {
		return nil, false
	}
	chain = along(chain, resolved)
	if options, ok := asList(resolved["enum"]); ok {
		choices := make([]Option, len(options))
		for index, option := range options {
			choices[index] = newOption(option, optionEntry(resolved, option))
		}
		return choices, true
	}
	if constant, found := resolved["const"]; found {
		var entry map[string]any
		if branch {
			entry = annotationsOf(value, resolve, nil)
		}
		return []Option{newOption(constant, entry)}, true
	}
	if branches, ok := asList(resolved["oneOf"]); ok {
		// Only a list of choices gives its branches' annotations to the choices. Any other branch's are a field's.
		list := isConstList(resolved, resolve)
		choices := []Option{}
		for _, each := range branches {
			found, ok := choicesOf(each, resolve, list, chain)
			if !ok {
				return nil, false
			}
			for _, option := range found {
				listed := false
				for _, other := range choices {
					listed = listed || same(other.Value, option.Value)
				}
				if !listed {
					choices = append(choices, option)
				}
			}
		}
		return choices, true
	}
	if items, found := resolved["items"]; found && resolved["type"] == "array" {
		return choicesOf(items, resolve, false, chain)
	}
	return nil, false
}

func valuesOf(value any, resolve resolver) ([]any, bool) {
	choices, listed := choicesOf(value, resolve, false, nil)
	values := make([]any, len(choices))
	for index, choice := range choices {
		values[index] = choice.Value
	}
	return values, listed
}

func optionsOf(value any, resolve resolver) []Option {
	choices, _ := choicesOf(value, resolve, false, nil)
	if choices == nil {
		return []Option{}
	}
	return choices
}

// fieldOptionsOf gives an object's fields' choices by dot path, only for fields that list some.
func fieldOptionsOf(value any, resolve resolver) map[string][]Option {
	return byPath(value, resolve, func(property any, _ bool) ([]Option, bool) {
		return choicesOf(property, resolve, false, nil)
	})
}

// fieldKeysOf gives the keys of an object's fields, the ones its order lists
// first, then the rest in key order, since Go's maps keep no order.
func fieldKeysOf(value any, resolve resolver) []string {
	resolved := rulesOf(value, resolve)
	properties := asMap(resolved["properties"])
	if properties == nil {
		return []string{}
	}
	ordered := []string{}
	listed := map[string]bool{}
	order := annotationsOf(value, resolve, nil)["order"]
	if order == nil {
		order = child(resolved["annotations"], "order")
	}
	names, _ := asList(order)
	for _, item := range names {
		if key, isText := item.(string); isText {
			if _, found := properties[key]; found && !listed[key] {
				listed[key] = true
				ordered = append(ordered, key)
			}
		}
	}
	for _, key := range sortedKeys(properties) {
		if !listed[key] {
			ordered = append(ordered, key)
		}
	}
	return ordered
}

// allowsOtherKeys reports whether an object takes keys its properties do not list: any, for one without properties.
func allowsOtherKeys(value any, resolve resolver) bool {
	resolved := rulesOf(value, resolve)
	if resolved == nil {
		return false
	}
	return truthy(resolved["additionalProperties"]) || asMap(resolved["properties"]) == nil
}

// renderAsOf gives what a node's rules say a field renders as, or empty for a oneOf of shapes.
// chain holds the nodes on the way, so a schema that comes back to itself, such as a list of such lists, stops.
func renderAsOf(value any, resolve resolver, chain []uintptr) RenderAs {
	resolved := resolveNode(value, resolve)
	if resolved == nil || onWay(chain, resolved) {
		return ""
	}
	chain = along(chain, resolved)
	_, isEnum := asList(resolved["enum"])
	_, isConst := resolved["const"]
	if isEnum || isConst || isConstList(resolved, resolve) {
		if values, listed := valuesOf(resolved, resolve); isBox(values, listed) {
			return RenderAsBoolean
		}
		return RenderAsSelect
	}
	if _, isOneOf := asList(resolved["oneOf"]); isOneOf {
		// A nullable field is what its other branch is.
		if rules := nonNullBranch(resolved, resolve, nil); rules != nil {
			return renderAsOf(rules, resolve, chain)
		}
		return ""
	}
	switch resolved["type"] {
	case "string":
		switch resolved["format"] {
		case "date":
			return RenderAsDate
		case "date-time":
			return RenderAsDateTime
		case "semver":
			return RenderAsVersion
		}
		return RenderAsText
	case "array":
		if renderAsOf(resolved["items"], resolve, chain) == RenderAsSelect {
			return RenderAsMultiselect
		}
		return RenderAsList
	case "integer", "number":
		return RenderAsNumber
	case "boolean":
		return RenderAsBoolean
	}
	if isObjectNode(resolved) {
		return RenderAsObject
	}
	return ""
}
