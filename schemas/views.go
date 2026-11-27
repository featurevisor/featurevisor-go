package schemas

import (
	"encoding/json"
	"strings"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// adjuster applies a node's mutations whose conditions match the value at it and the context.
func adjuster(resolve resolver, context featurevisor.Context, schema string) adjustFunc {
	return func(value any, at any) any {
		object := asMap(value)
		if object == nil || !hasMutations(object) {
			return value
		}
		rules, err := mutatedRules(object, matchingMutations(object, at, context, resolve, schema))
		if err != nil {
			return value
		}
		return rules
	}
}

// mapChildren copies a node with each child mapped: a property with its key,
// items and an open object's values with [] or *, a branch with neither.
func mapChildren(object node, mapChild func(child any, key string, many string) any) node {
	copied := make(map[string]any, len(object))
	for key, value := range object {
		copied[key] = value
	}
	if properties := asMap(object["properties"]); properties != nil {
		mapped := make(map[string]any, len(properties))
		for key, property := range properties {
			mapped[key] = mapChild(property, key, "")
		}
		copied["properties"] = mapped
	}
	if items := asMap(object["items"]); items != nil {
		copied["items"] = mapChild(items, "", "[]")
	}
	if additional := asMap(object["additionalProperties"]); additional != nil {
		copied["additionalProperties"] = mapChild(additional, "", "*")
	}
	if branches, ok := asList(object["oneOf"]); ok {
		mapped := make([]any, len(branches))
		for index, branch := range branches {
			mapped[index] = mapChild(branch, "", "")
		}
		copied["oneOf"] = mapped
	}
	return copied
}

// resolveTree gives a node's subtree for a value, with the matching mutations
// applied at every node for the value there. References are inlined, so each
// use of a schema, such as a billing and a shipping address, resolves for its
// own value. Items and the values of an open object resolve for no value, since
// each is its own.
func resolveTree(value any, at any, adjust adjustFunc, resolve resolver, seen []string) any {
	current := adjust(value, at)
	object := asMap(current)
	if object == nil {
		return current
	}
	key, isReference := asString(object["schema"])
	if !isReference {
		return mapChildren(object, func(child any, name string, many string) any {
			var childValue any
			if many == "" {
				if name != "" {
					childValue = asMap(at)[name]
				} else {
					childValue = at
				}
			}
			return resolveTree(child, childValue, adjust, resolve, seen)
		})
	}
	for _, earlier := range seen {
		if earlier == key {
			return current
		}
	}
	target := resolve.node(key)
	if target == nil {
		return current
	}
	inner := asMap(resolveTree(target, at, adjust, resolve, append(append([]string{}, seen...), key)))
	// The reference's own annotations win over the referenced schema's, as they do outside a view.
	result := make(map[string]any, len(inner))
	for name, item := range inner {
		result[name] = item
	}
	annotations := map[string]any{}
	for name, item := range asMap(inner["annotations"]) {
		annotations[name] = item
	}
	for name, item := range asMap(object["annotations"]) {
		annotations[name] = item
	}
	result["annotations"] = annotations
	return result
}

// place copies values with a value at a path, so the fields around it read as they will. [] and * name no one place.
func place(values any, steps []step, value any) any {
	if len(steps) == 0 {
		return value
	}
	s := steps[0]
	switch s.kind {
	case stepKey:
		copied := map[string]any{}
		for key, item := range asMap(values) {
			copied[key] = item
		}
		copied[s.key] = place(asMap(values)[s.key], steps[1:], value)
		return copied
	case stepIndex:
		list, _ := asList(values)
		copied := append([]any{}, list...)
		for len(copied) <= s.index {
			copied = append(copied, nil)
		}
		copied[s.index] = place(copied[s.index], steps[1:], value)
		return copied
	}
	return values
}

// inputsOf calls back with the input paths conditions read, in input and valueFrom, through every group.
func inputsOf(conditions any, found func(path any)) {
	// Datafiles can carry conditions as JSON text, as features' are.
	if text, isText := conditions.(string); isText {
		trimmed := strings.TrimSpace(text)
		if !(strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, `"`)) {
			return
		}
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) != nil {
			return
		}
		conditions = parsed
	}
	if list, isList := asList(conditions); isList {
		for _, item := range list {
			inputsOf(item, found)
		}
		return
	}
	object := asMap(conditions)
	if object == nil {
		return
	}
	found(object["input"])
	if from := asMap(object["valueFrom"]); from != nil {
		found(from["input"])
	}
	for _, group := range []string{"and", "or", "not"} {
		inputsOf(object[group], found)
	}
}

// readsOf gives the fields, relative to a node, that the conditions of its
// mutations and issues read, at any depth and through references, as At takes
// paths: accountType, address.country or items[].room.
func readsOf(value any, resolve resolver) []string {
	reads := []string{}
	join := func(at string, path string) string {
		if at == "" {
			return path
		}
		return at + "." + path
	}
	var visit func(current any, at string, seen []string)
	visit = func(current any, at string, seen []string) {
		object := asMap(current)
		if object == nil {
			return
		}
		for _, list := range []string{"mutations", "issues"} {
			entries, _ := asList(object[list])
			for _, entry := range entries {
				inputsOf(asMap(entry)["conditions"], func(path any) {
					text, isText := path.(string)
					if !isText {
						return
					}
					joined := join(at, text)
					for _, read := range reads {
						if read == joined {
							return
						}
					}
					reads = append(reads, joined)
				})
			}
		}
		if key, isReference := asString(object["schema"]); isReference {
			repeated := false
			for _, earlier := range seen {
				repeated = repeated || earlier == key
			}
			if !repeated {
				visit(resolve.node(key), at, append(append([]string{}, seen...), key))
			}
		}
		// Children in key order, since Go's maps have none.
		if properties := asMap(object["properties"]); properties != nil {
			for _, key := range sortedKeys(properties) {
				visit(properties[key], join(at, key), seen)
			}
		}
		if items, found := object["items"]; found {
			visit(items, at+"[]", seen)
		}
		if additional, found := object["additionalProperties"]; found {
			visit(additional, join(at, "*"), seen)
		}
		branches, _ := asList(object["oneOf"])
		for _, branch := range branches {
			visit(branch, at, seen)
		}
	}
	visit(value, "", nil)
	return reads
}
