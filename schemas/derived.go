package schemas

// nonNullBranch gives the branch a nullable field's rules come from: a oneOf whose other branches only allow null.
func nonNullBranch(object node, resolve resolver) node {
	branches, isList := asList(object["oneOf"])
	if !isList {
		return object
	}
	rules := []node{}
	for _, branch := range branches {
		resolved := resolveNode(branch, resolve)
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

func isObjectNode(object node) bool {
	if object == nil {
		return false
	}
	_, hasType := object["type"]
	return object["type"] == "object" || (!hasType && asMap(object["properties"]) != nil)
}

// takesNull reports whether a node takes null: a const null, an enum listing it, or a oneOf branch that does.
func takesNull(value any, resolve resolver, depth int) bool {
	resolved := resolveNode(value, resolve)
	if resolved == nil || depth > 64 {
		return false
	}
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
		if takesNull(branch, resolve, depth+1) {
			return true
		}
	}
	return false
}

// isBooleanChoice reports whether a choice is between booleans, such as const true for accepting terms.
func isBooleanChoice(values []any, listed bool) bool {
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
	return some
}

// emptyFails reports whether an input left empty fails a field's rules, as required tells a browser.
func emptyFails(rules node, resolve resolver) bool {
	if rules["type"] == "boolean" {
		return false
	}
	if rules["type"] == "array" {
		minItems, _ := number(rules["minItems"])
		return minItems > 0
	}
	values, listed := valuesOf(rules, resolve)
	if !isBooleanChoice(values, listed) {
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

func floatPointer(value any) *float64 {
	if n, ok := number(value); ok {
		return &n
	}
	return nil
}

func constraintsOf(value any, required bool, resolve resolver) Constraints {
	constraints := Constraints{}
	resolved := resolveNode(value, resolve)
	var rules node
	if resolved != nil {
		rules = nonNullBranch(resolved, resolve)
	}
	if required && !takesNull(resolved, resolve, 0) && (rules == nil || emptyFails(rules, resolve)) {
		constraints.Required = true
	}
	if rules == nil {
		return constraints
	}
	switch rules["type"] {
	case "string":
		constraints.MinLength = intPointer(rules["minLength"])
		constraints.MaxLength = intPointer(rules["maxLength"])
	case "integer", "number":
		constraints.Min = floatPointer(rules["minimum"])
		constraints.Max = floatPointer(rules["maximum"])
		if rules["type"] == "integer" {
			step := 1.0
			constraints.Step = &step
		}
	case "array":
		constraints.Multiple = true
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
			path := prefix + key
			isRequired := false
			for _, name := range required {
				isRequired = isRequired || name == key
			}
			if found, ok := read(property, isRequired); ok {
				result[path] = found
			}
			if child := resolveNode(property, resolve); isObjectNode(child) && !onWay(chain, child) {
				collect(child, path+".", chain)
			}
		}
	}
	if resolved := resolveNode(value, resolve); isObjectNode(resolved) {
		collect(resolved, "", nil)
	}
	return result
}

// fieldConstraintsOf gives an object's fields' constraints by dot path.
func fieldConstraintsOf(value any, resolve resolver) map[string]Constraints {
	return byPath(value, resolve, func(property any, required bool) (Constraints, bool) {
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
	resolved := resolveNode(value, resolve)
	properties := asMap(resolved["properties"])
	if properties == nil {
		return []string{}
	}
	ordered := []string{}
	contains := func(key string) bool {
		for _, existing := range ordered {
			if existing == key {
				return true
			}
		}
		return false
	}
	order, _ := asList(annotationsOf(value, resolve, nil)["order"])
	for _, item := range order {
		if key, isText := item.(string); isText {
			if _, found := properties[key]; found && !contains(key) {
				ordered = append(ordered, key)
			}
		}
	}
	for _, key := range sortedKeys(properties) {
		if !contains(key) {
			ordered = append(ordered, key)
		}
	}
	return ordered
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
		if values, listed := valuesOf(resolved, resolve); isBooleanChoice(values, listed) {
			return RenderAsBoolean
		}
		return RenderAsSelect
	}
	if _, isOneOf := asList(resolved["oneOf"]); isOneOf {
		// A nullable field is what its other branch is.
		if rules := nonNullBranch(resolved, resolve); rules != nil {
			return renderAsOf(rules, resolve, chain)
		}
		return ""
	}
	switch resolved["type"] {
	case "string":
		switch resolved["format"] {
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
