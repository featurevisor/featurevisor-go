package schemas

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// adjuster applies a node's mutations whose conditions match the value at it, in the schema's package
// evaluation. A node whose mutations cannot be applied stays as it is, since a view describes a form
// and validating reports the failure.
func (s *store) adjuster(match matcher) adjustFunc {
	return func(value any, at any) any {
		object := asMap(value)
		if object == nil || !hasMutations(object) {
			return value
		}
		rules, err := s.rules(object, matchingMutations(object, at, match))
		if err != nil {
			return value
		}
		return rules
	}
}

// adjusted is what an adjuster gave for a node and the value at it, kept where neither the values nor
// the context change. Its entries keep the nodes and values they are found by, so those addresses stay their own.
type adjusted struct {
	mu    sync.Mutex
	nodes map[uintptr]*adjustedNode
}

type adjustedNode struct {
	node       node
	objects    map[objectKey]adjustedValue
	primitives map[any]any
}

type adjustedValue struct {
	value any
	rules any
}

// adjusterIn is adjuster for a validation, which asks each node's conditions once for a value.
func adjusterIn(r *run, s *store) adjustFunc {
	return func(value any, at any) any {
		object := asMap(value)
		if object == nil || !hasMutations(object) {
			return value
		}
		mutations, _ := asList(object["mutations"])
		var id string
		if len(mutations) <= 64 {
			id = idOfMask(r.maskFor(object, mutations, at))
		} else {
			id = matchingMutations(object, at, r.matcherFunc())
		}
		rules, err := s.rules(object, id)
		if err != nil {
			return value
		}
		return rules
	}
}

// adjustOnce gives an adjuster that asks once for each node and value. Every field of a form walks
// from the schema's root, so without it each would match all of the root's mutations again.
func adjustOnce(adjust adjustFunc, known *adjusted) adjustFunc {
	return func(value any, at any) any {
		object := asMap(value)
		if object == nil {
			return value
		}
		if _, isList := asList(object["mutations"]); !isList {
			return value
		}
		key, isObject := objectKeyOf(at)
		known.mu.Lock()
		byNode := known.nodes[identity(object)]
		if byNode == nil {
			if known.nodes == nil {
				known.nodes = map[uintptr]*adjustedNode{}
			}
			byNode = &adjustedNode{node: object}
			known.nodes[identity(object)] = byNode
		}
		var rules any
		var found bool
		if isObject {
			var entry adjustedValue
			entry, found = byNode.objects[key]
			rules = entry.rules
		} else {
			rules, found = byNode.primitives[at]
		}
		known.mu.Unlock()
		if found {
			return rules
		}
		rules = adjust(value, at)
		known.mu.Lock()
		if isObject {
			if byNode.objects == nil {
				byNode.objects = map[objectKey]adjustedValue{}
			}
			byNode.objects[key] = adjustedValue{value: at, rules: rules}
		} else {
			if byNode.primitives == nil {
				byNode.primitives = map[any]any{}
			}
			byNode.primitives[at] = rules
		}
		known.mu.Unlock()
		return rules
	}
}

// alwaysMatch matches the mutations that always apply, for what describes a schema without an input.
func alwaysMatch(conditions any, _ featurevisor.ConditionReader) bool { return conditions == "*" }

// holdsEntries reports whether a schema has issues entries at any depth, or a mutation that writes them, through references too.
func holdsEntries(object any, resolve resolver) bool {
	return someNode(object, resolve, func(each node) bool {
		if entries, _ := asList(each["issues"]); len(entries) > 0 {
			return true
		}
		mutations, _ := asList(each["mutations"])
		for _, item := range mutations {
			operations, _ := asList(asMap(item)["operations"])
			for _, operation := range operations {
				path, _ := asList(asMap(operation)["path"])
				if slices.Contains(path, "issues") {
					return true
				}
			}
		}
		return false
	})
}

// readsInputCondition reports whether conditions read the value at their node, through input or a valueFrom that reads it.
func readsInputCondition(conditions any) bool {
	found := false
	inputsOf(conditions, func(string) { found = true })
	return found
}

// contextOnly gives a matcher for what describes a schema without an input: conditions that read the
// input do not match, and those that read only the context, or nothing, as *, are answered.
func contextOnly(match matcher) matcher {
	return func(conditions any, input featurevisor.ConditionReader) bool {
		return !readsInputCondition(conditions) && match(conditions, input)
	}
}

// contextMutates reports whether a schema has mutations, at any depth and through references, whose conditions read the context alone.
func contextMutates(object any, resolve resolver) bool {
	return someNode(object, resolve, func(each node) bool {
		mutations, _ := asList(each["mutations"])
		for _, item := range mutations {
			if mutation := asMap(item); mutation != nil && mutation["conditions"] != "*" && !readsInputCondition(mutation["conditions"]) {
				return true
			}
		}
		return false
	})
}

// alwaysChanges reports whether a schema has mutations that always apply, at any depth, which the build could not apply itself.
func alwaysChanges(object any, resolve resolver) bool {
	return someNode(object, resolve, func(each node) bool {
		mutations, _ := asList(each["mutations"])
		for _, mutation := range mutations {
			if asMap(mutation)["conditions"] == "*" {
				return true
			}
		}
		return false
	})
}

// childrenOf calls back with each child of a node: a property with its key, the items and an open
// object's values with [] and *, and a oneOf branch with none, in key order, since Go's maps keep none.
func childrenOf(object node, each func(child any, name string, many string) bool) {
	if properties := asMap(object["properties"]); properties != nil {
		for _, key := range sortedKeys(properties) {
			if !each(properties[key], key, "") {
				return
			}
		}
	}
	if items := asMap(object["items"]); items != nil {
		if !each(items, "", "[]") {
			return
		}
	}
	if additional := asMap(object["additionalProperties"]); additional != nil {
		if !each(additional, "", "*") {
			return
		}
	}
	if branches, ok := asList(object["oneOf"]); ok {
		for _, branch := range branches {
			if !each(branch, "", "") {
				return
			}
		}
	}
}

// mapChildren gives a node with each child mapped: a property with its key, the items and an open
// object's values with [] and *, and a oneOf branch with none. The node itself comes back when every
// child maps to itself, so only what a mutation, a keyword that reads or a reference changes is copied.
func mapChildren(object node, mapChild func(child any, name string, many string) any) node {
	var copied map[string]any
	change := func(key string, value any) {
		if copied == nil {
			copied = make(map[string]any, len(object))
			for each, item := range object {
				copied[each] = item
			}
		}
		copied[key] = value
	}
	if properties := asMap(object["properties"]); properties != nil {
		var mapped map[string]any
		for key, property := range properties {
			found := mapChild(property, key, "")
			if mapped == nil && !identical(found, property) {
				mapped = make(map[string]any, len(properties))
				for each, item := range properties {
					mapped[each] = item
				}
			}
			if mapped != nil {
				mapped[key] = found
			}
		}
		if mapped != nil {
			change("properties", mapped)
		}
	}
	if items := asMap(object["items"]); items != nil {
		if found := mapChild(items, "", "[]"); !identical(found, items) {
			change("items", found)
		}
	}
	if additional := asMap(object["additionalProperties"]); additional != nil {
		if found := mapChild(additional, "", "*"); !identical(found, additional) {
			change("additionalProperties", found)
		}
	}
	if branches, ok := asList(object["oneOf"]); ok {
		var mapped []any
		for index, branch := range branches {
			found := mapChild(branch, "", "")
			if mapped == nil && !identical(found, branch) {
				mapped = make([]any, len(branches))
				copy(mapped, branches[:index])
			}
			if mapped != nil {
				mapped[index] = found
			}
		}
		if mapped != nil {
			change("oneOf", mapped)
		}
	}
	if copied == nil {
		return object
	}
	return copied
}

// inlinedKey is where a node of a view keeps the schemas it came through, whose references resolveTree put it in place of.
const inlinedKey = "\x00inlined"

// referencesOf gives the keys of the schemas a node references, one through another and through a
// nullable one's branch, in a view or outside one.
func referencesOf(value any, resolve resolver) []string {
	object := asMap(value)
	if object == nil {
		return []string{}
	}
	if branches, isList := asList(object["oneOf"]); isList {
		var only any
		count := 0
		for _, branch := range branches {
			if constant, found := asMap(branch)["const"]; !found || constant != nil {
				only = branch
				count++
			}
		}
		if count == 1 {
			return referencesOf(only, resolve)
		}
		return []string{}
	}
	keys := []string{}
	inlined, _ := asList(object[inlinedKey])
	for _, key := range inlined {
		keys = append(keys, key.(string))
	}
	for current := object; current != nil; {
		key, isReference := asString(current["schema"])
		if !isReference || slices.Contains(keys, key) {
			break
		}
		keys = append(keys, key)
		current = referenceOf(current, resolve)
	}
	return keys
}

// fieldOf gives a map's value for a key, or absent where it has none, which differs from null.
func fieldOf(value any, key string) any {
	if found, ok := asMap(value)[key]; ok {
		return found
	}
	return absent
}

// resolveTree gives a node's subtree for a value, with the matching mutations applied at every node
// for the value there, and what its keywords read in their place. References are inlined, so each
// use of a schema, such as a billing and a shipping address, resolves for its own value. Items and
// the values of an open object resolve for no value, since each is its own, and keep every variant to
// choose from, as a node does outside a view. read is what its keywords read, or nil for a schema
// that reads nothing, whose nodes hold their values, around the object the node's value sits in, and
// open whether the node stands for no one value. hops counts the steps taken since the walk last went
// into a field, which a schema that is a variant of itself would take without end.
func resolveTree(object any, value any, adjust adjustFunc, resolve resolver, read reader, around any, open bool, seen []string, hops int) any {
	adjusted := adjust(object, value)
	if hops > maxReferenceDepth {
		return adjusted
	}
	rules := asMap(adjusted)
	if rules == nil {
		return adjusted
	}
	current := rules
	if read != nil && (len(readKeywords(rules)) > 0 || isDefaultRead(rules)) {
		current = describeKeywords(rules, read, around)
	}
	key, isReference := asString(current["schema"])
	if !open && !isReference {
		if variant := variantFor(current, value, resolve); variant != nil {
			return resolveTree(variant, value, adjust, resolve, read, around, open, seen, hops+1)
		}
	}
	if !isReference {
		// What the value's own keys bring is required of it as any key is.
		if asMap(current["dependentRequired"]) != nil {
			required := []any{}
			for _, need := range requiredKeys(current, value) {
				required = append(required, need.key)
			}
			current = merged(current, map[string]any{"required": required})
		}
		return mapChildren(current, func(child any, name string, many string) any {
			var childValue any = value
			if many != "" {
				childValue = absent
			} else if name != "" {
				childValue = fieldOf(value, name)
			}
			childAround := around
			if name != "" || many == "*" {
				childAround = value
			}
			return resolveTree(child, childValue, adjust, resolve, read, childAround, open || many != "", seen, 0)
		})
	}
	var target node
	if !slices.Contains(seen, key) {
		target = referenceOf(current, resolve)
	}
	if target == nil {
		return current
	}
	inner := asMap(resolveTree(target, value, adjust, resolve, read, around, open, append(append([]string{}, seen...), key), hops+1))
	// The reference's own annotations win over the referenced schema's, as they do outside a view.
	found := merged(inner, map[string]any{"annotations": merged(inner["annotations"], current["annotations"])})
	through := []any{key}
	through = append(through, listed(inner[inlinedKey], nil)...)
	found[inlinedKey] = through
	return found
}

// writesReads reports whether a value a mutation writes holds a keyword that reads, at any depth.
func writesReads(value any) bool {
	if list, isList := asList(value); isList {
		for _, item := range list {
			if writesReads(item) {
				return true
			}
		}
		return false
	}
	object := asMap(value)
	if object == nil {
		return false
	}
	if len(readKeywords(object)) > 0 || isDefaultRead(object) {
		return true
	}
	for _, field := range object {
		if writesReads(field) {
			return true
		}
	}
	return false
}

// operationReads reports whether a mutation's operation can leave a keyword that reads: one it
// writes, or one in a node it writes.
func operationReads(operation node) bool {
	path, _ := asList(operation["path"])
	var last any
	if len(path) > 0 {
		last = path[len(path)-1]
	}
	value := operation["value"]
	if writesReads(value) {
		return true
	}
	if asMap(value) != nil {
		if name, isText := last.(string); isText && (slices.Contains(readKeywordNames, name) || name == "default") {
			return true
		}
	}
	return last == "annotations" && isDefaultRead(node{"annotations": value})
}

// someNode reports whether a test holds for a node or any under it, at any depth and through references.
func someNode(value any, resolve resolver, test func(each node) bool) bool {
	return someNodeSeen(value, resolve, test, map[string]bool{})
}

func someNodeSeen(value any, resolve resolver, test func(each node) bool, seen map[string]bool) bool {
	object := asMap(value)
	if object == nil {
		return false
	}
	if test(object) {
		return true
	}
	if key, isReference := asString(object["schema"]); isReference && !seen[key] {
		seen[key] = true
		if someNodeSeen(referenceOf(object, resolve), resolve, test, seen) {
			return true
		}
	}
	found := false
	childrenOf(object, func(child any, _ string, _ string) bool {
		found = someNodeSeen(child, resolve, test, seen)
		return !found
	})
	return found
}

// holdsReads reports whether a node's own keywords or default are read, or can be once one of its mutations matches.
func holdsReads(object node) bool {
	if len(readKeywords(object)) > 0 || isDefaultRead(object) {
		return true
	}
	mutations, _ := asList(object["mutations"])
	for _, mutation := range mutations {
		operations, _ := asList(asMap(mutation)["operations"])
		for _, operation := range operations {
			if operationReads(asMap(operation)) {
				return true
			}
		}
	}
	return false
}

// readsValues reports whether any keyword of a node, at any depth and through references, or any
// default beside them, is read rather than written, or can be once a mutation matches, so what
// describes the node depends on the context.
func readsValues(object any, resolve resolver) bool {
	return someNode(object, resolve, holdsReads)
}

// followsContext reports whether a node's answers follow the context, at any depth and through
// references: through what its keywords read, or through a condition of its mutations or issues
// that reads more than the value validated.
func followsContext(object any, resolve resolver) bool {
	return someNode(object, resolve, func(each node) bool {
		if holdsReads(each) {
			return true
		}
		for _, name := range []string{"mutations", "issues"} {
			entries, _ := asList(each[name])
			for _, entry := range entries {
				if fields := asMap(entry); fields != nil && readsOutside(fields["conditions"]) {
					return true
				}
			}
		}
		return false
	})
}

// place gives values with a value at a path, so the fields around it read as they will: the values
// themselves where they hold it already, as they do for every field of a form but the one that
// changes, or a copy. [] and * name no one place. A value that is absent leaves its key out. A path of
// more than maxPathSteps, or an index more than maxPlacedGap past the end of its list, is not placed,
// since a caller's path or number would otherwise make values that deep or a list that long, and false
// says so, for the value to be judged on its own.
func place(values any, steps []step, value any) (any, bool) {
	if len(steps) > maxPathSteps {
		return values, false
	}
	if len(steps) == 0 {
		return value, true
	}
	s := steps[0]
	switch s.kind {
	case stepKey:
		held := fieldOf(values, s.key)
		inside, placed := place(held, steps[1:], value)
		if !placed {
			return values, false
		}
		if _, isObject := values.(map[string]any); isObject && identical(inside, held) {
			return values, true
		}
		copied := merged(values)
		if inside == absent {
			delete(copied, s.key)
		} else {
			copied[s.key] = inside
		}
		return copied, true
	case stepIndex:
		list, isList := asList(values)
		if s.index > len(list)+maxPlacedGap {
			return values, false
		}
		var at any = absent
		if s.index < len(list) {
			at = list[s.index]
		}
		inside, placed := place(at, steps[1:], value)
		if !placed {
			return values, false
		}
		if inside == absent {
			inside = nil
		}
		if isList && s.index < len(list) && identical(inside, list[s.index]) {
			return values, true
		}
		copied := append([]any{}, list...)
		for len(copied) <= s.index {
			copied = append(copied, nil)
		}
		copied[s.index] = inside
		return copied, true
	}
	return values, true
}

// maxPlacedGap is how far past the end of a list a value is placed, as a form's new row would be.
const maxPlacedGap = 1024

// joinDots joins a dot path, as conditions and entries write the fields they read, to a node's path,
// written as Field takes paths, each key quoted where a path would read it otherwise.
func joinDots(at string, path string) string {
	if path == "" {
		return at
	}
	for _, key := range strings.Split(path, ".") {
		at = joinKey(at, key)
	}
	return at
}

// childPath gives the path of a node's child, as childrenOf names it: a key, its items or its values, or a branch at its own.
func childPath(at string, name string, many string) string {
	switch {
	case name != "":
		return joinKey(at, name)
	case many == "[]":
		return at + "[]"
	case many != "":
		return joinPaths(at, "*")
	}
	return at
}

// readsOf gives the fields, relative to a node, that its rules read beside the one they judge: those
// the conditions of its mutations and issues name, those that bring others through dependentRequired,
// and those a keyword looks up its value by, at any depth and through references, as Field takes
// paths: accountType, address.country or items[].room.
func readsOf(value any, resolve resolver) []string {
	reads := []string{}
	add := func(read string) {
		if !slices.Contains(reads, read) {
			reads = append(reads, read)
		}
	}
	var visit func(current any, at string, seen []string, owner *string)
	visit = func(current any, at string, seen []string, owner *string) {
		object := asMap(current)
		if object == nil {
			return
		}
		join := func(path string) string { return joinDots(at, path) }
		// A lookup's key is a field beside this one, which nothing names from the field itself.
		if owner != nil {
			for _, keyword := range readKeywords(object) {
				inputsOfSource(object[keyword], func(path string) { add(joinDots(*owner, path)) })
			}
		}
		for _, name := range []string{"mutations", "issues"} {
			entries, _ := asList(object[name])
			for _, entry := range entries {
				inputsOf(asMap(entry)["conditions"], func(path string) { add(join(path)) })
			}
		}
		// What a mutation writes reads once it matches, as what the node holds does.
		for _, write := range writesOf(object, resolve) {
			visit(write.written.part, joinPaths(at, write.written.at), seen, ownerOf(at, write.written, owner))
		}
		// What tells variants apart is read, to know which fields there are.
		if found := variantsOf(object, resolve); found != nil {
			add(joinKey(at, found.key))
		}
		// A key that brings others is read, to know whether they are required.
		for _, trigger := range sortedKeys(asMap(object["dependentRequired"])) {
			add(joinKey(at, trigger))
		}
		if key, isReference := asString(object["schema"]); isReference && !slices.Contains(seen, key) {
			visit(referenceOf(object, resolve), at, append(append([]string{}, seen...), key), owner)
		}
		childrenOf(object, func(child any, name string, many string) bool {
			childAt := childPath(at, name, many)
			childOwner := owner
			if name != "" || many == "*" {
				childOwner = &at
			}
			visit(child, childAt, seen, childOwner)
			return true
		})
	}
	visit(value, "", nil, nil)
	return reads
}

// pastNode is a schema an operation's path goes past, with the field that references it.
type pastNode struct {
	at   string
	node node
}

// written is the part of a node that a mutation's operation writes.
type written struct {
	// at is the field it writes into, relative to the mutation's node, or an empty path for that node.
	at string
	// owner is the object that field sits in, when it is not the mutation's node itself.
	owner    string
	hasOwner bool
	// before is what the field's node holds where nothing matches.
	before any
	// rest is the path left inside the field's node: empty when the whole node is written.
	rest []any
	// part is the field's node as the operation writes it, with nothing but what it writes.
	part any
	// past are the schemas its path goes past, each with the field that references it.
	past []pastNode
}

// writtenBy follows an operation's path through properties, items and references to the field it writes into.
func writtenBy(operation node, object node, resolve resolver) written {
	path, _ := asList(operation["path"])
	result := written{before: object}
	index := 0
follow:
	for index < len(path) {
		var next any
		if index+1 < len(path) {
			next = path[index+1]
		}
		var passed []node
		for each := asMap(result.before); each != nil; {
			if _, isReference := each["schema"].(string); !isReference {
				break
			}
			target := referenceOf(each, resolve)
			if target == nil {
				break
			}
			repeated := false
			for _, earlier := range passed {
				repeated = repeated || identity(earlier) == identity(target)
			}
			if repeated {
				break
			}
			passed = append(passed, target)
			result.past = append(result.past, pastNode{at: result.at, node: target})
			each = target
		}
		result.before = followNode(result.before, resolve, nil)
		name, isName := next.(string)
		position, isPosition := number(next)
		switch {
		case path[index] == "properties" && isName:
			result.owner, result.hasOwner = result.at, true
			result.at = joinKey(result.at, name)
			result.before = child(child(result.before, "properties"), name)
			index += 2
		case path[index] == "items":
			result.at += "[]"
			result.before = child(result.before, "items")
			index++
		case path[index] == "oneOf" && isPosition:
			// A branch's fields sit where the node's do.
			branches, _ := asList(child(result.before, "oneOf"))
			result.before = nil
			if position >= 0 && int(position) < len(branches) && position == float64(int(position)) {
				result.before = branches[int(position)]
			}
			index += 2
		default:
			break follow
		}
	}
	result.rest = path[index:]
	part := operation["value"]
	for step := len(result.rest) - 1; step >= 0; step-- {
		inside := part
		if key, isText := result.rest[step].(string); isText {
			part = map[string]any{key: inside}
		} else {
			part = []any{inside}
		}
	}
	result.part = part
	return result
}

// operationWrite is an operation of a node's mutations, with its mutation and what it writes.
type operationWrite struct {
	mutation  node
	operation node
	written   written
}

// writesOf gives every operation of a node's mutations, with its mutation and what it writes.
func writesOf(object node, resolve resolver) []operationWrite {
	var writes []operationWrite
	mutations, _ := asList(object["mutations"])
	for _, item := range mutations {
		mutation := asMap(item)
		operations, isList := asList(mutation["operations"])
		if mutation == nil || !isList {
			continue
		}
		for _, entry := range operations {
			operation := asMap(entry)
			if _, hasPath := asList(operation["path"]); operation != nil && hasPath {
				writes = append(writes, operationWrite{mutation: mutation, operation: operation, written: writtenBy(operation, object, resolve)})
			}
		}
	}
	return writes
}

// ownerOf gives the object around the field an operation writes into, whose fields a lookup there reads.
func ownerOf(at string, w written, owner *string) *string {
	if !w.hasOwner {
		return owner
	}
	text := joinPaths(at, w.owner)
	return &text
}

// namesIn adds the names a value lists, a string, strings, or the lists of a map, for a change to what is required.
func namesIn(value any, into *[]string) {
	switch v := value.(type) {
	case string:
		if !slices.Contains(*into, v) {
			*into = append(*into, v)
		}
	case []any:
		for _, item := range v {
			namesIn(item, into)
		}
	case map[string]any:
		for _, key := range sortedKeys(v) {
			namesIn(v[key], into)
		}
	}
}

// changedFields gives the fields, relative to a node, that one of its mutation's operations changes:
// the field it writes into, or for a change to what that object requires, every field it names. One
// that sets or removes a whole list changes every field the list can hold too, whether the node,
// another mutation or a schema it reaches into put it there. A change to messages changes no rule.
func changedFields(operation node, w written, listedBy func(at string, keyword string) []any, resolve resolver) []string {
	keyword := ""
	if len(w.rest) > 0 {
		keyword, _ = w.rest[0].(string)
	}
	if keyword == "required" || keyword == "dependentRequired" {
		names := []string{}
		namesIn(operation["value"], &names)
		if op := operation["op"]; op == "set" || op == "remove" {
			namesIn(child(w.before, keyword), &names)
			for _, other := range listedBy(w.at, keyword) {
				namesIn(other, &names)
			}
			// A change to one use of a schema comes after the schema's own, so it undoes those too.
			for _, past := range w.past {
				for _, earlier := range writesOf(past.node, resolve) {
					if joinPaths(past.at, earlier.written.at) == w.at && len(earlier.written.rest) > 0 && earlier.written.rest[0] == keyword {
						namesIn(earlier.operation["value"], &names)
					}
				}
			}
		}
		fields := make([]string, len(names))
		for index, name := range names {
			fields[index] = joinKey(w.at, name)
		}
		return fields
	}
	if w.at != "" {
		return []string{w.at}
	}
	return nil
}

// orderedSet is strings in the order first added, each once, without searching the list for one.
type orderedSet struct {
	list []string
	has  map[string]bool
}

func (o *orderedSet) add(item string) {
	if o.has[item] {
		return
	}
	if o.has == nil {
		o.has = map[string]bool{}
	}
	o.has[item] = true
	o.list = append(o.list, item)
}

// dependentsOf gives which fields, relative to a node, to validate again when another changes: for
// each field the conditions of a mutation or an issue entry read, at any depth and through
// references, the fields that mutation changes and the field that entry reports at, whether its
// conditions match now or not, as readsOf writes paths. An entry's params read too, since its
// message words what they read. An entry also waits while a field it reads is malformed, so what can
// change that field's rules changes the entry's answer, and any rule reads an excluded field as absent.
func dependentsOf(object any, resolve resolver) map[string][]string {
	index := map[string]*orderedSet{}
	type issueRead struct {
		reads  []string
		target string
	}
	var entries []issueRead
	// The fields whose exclusion a field decides, by that field.
	type hide struct{ by, field string }
	var hides []hide
	// The places whose required a mutation writes, and those it writes whole, which can change what
	// an object always requires.
	rewritten := map[string]bool{}
	add := func(read string, target string) {
		if target == "" || target == read {
			return
		}
		targets := index[read]
		if targets == nil {
			targets = &orderedSet{}
			index[read] = targets
		}
		targets.add(target)
	}
	var visit func(current any, at string, seen []string, owner *string)
	visit = func(current any, at string, seen []string, owner *string) {
		held := asMap(current)
		if held == nil {
			return
		}
		join := func(path string) string { return joinDots(at, path) }
		if owner != nil {
			for _, keyword := range readKeywords(held) {
				inputsOfSource(held[keyword], func(path string) { add(joinDots(*owner, path), at) })
			}
		}
		writes := writesOf(held, resolve)
		listedBy := func(field string, keyword string) []any {
			values := []any{}
			for _, each := range writes {
				if each.written.at == field && len(each.written.rest) > 0 && each.written.rest[0] == keyword {
					values = append(values, each.operation["value"])
				}
			}
			return values
		}
		for _, each := range writes {
			fields := changedFields(each.operation, each.written, listedBy, resolve)
			// A field written whole is excluded, or not, as what is written says.
			excludes := len(each.written.rest) == 0 || has(each.written.part, "excluded")
			if len(each.written.rest) == 0 || each.written.rest[0] == "required" {
				rewritten[joinPaths(at, each.written.at)] = true
			}
			inputsOf(each.mutation["conditions"], func(path string) {
				for _, field := range fields {
					add(join(path), joinPaths(at, field))
					if excludes {
						hides = append(hides, hide{by: join(path), field: joinPaths(at, field)})
					}
				}
			})
			// What it writes reads once the mutation matches, as what the node holds does.
			visit(each.written.part, joinPaths(at, each.written.at), seen, ownerOf(at, each.written, owner))
		}
		issues, _ := asList(held["issues"])
		for _, item := range issues {
			entry := asMap(item)
			if entry == nil {
				continue
			}
			target := at
			if path, isText := entry["path"].(string); isText {
				target = join(path)
			}
			reads := []string{}
			inputsOf(entry["conditions"], func(path string) { reads = append(reads, join(path)) })
			params := asMap(entry["params"])
			for _, name := range sortedKeys(params) {
				inputsOfSource(params[name], func(path string) { reads = append(reads, join(path)) })
			}
			entries = append(entries, issueRead{reads: reads, target: target})
		}
		// Choosing another variant takes away the fields of the one before.
		if found := variantsOf(held, resolve); found != nil {
			by := joinKey(at, found.key)
			for _, branch := range found.branches {
				for _, name := range sortedKeys(asMap(branch.node["properties"])) {
					add(by, joinKey(at, name))
					if name != found.key {
						hides = append(hides, hide{by: by, field: joinKey(at, name)})
					}
				}
			}
		}
		dependent := asMap(held["dependentRequired"])
		for _, trigger := range sortedKeys(dependent) {
			names := []string{}
			namesIn(dependent[trigger], &names)
			for _, name := range names {
				add(joinKey(at, trigger), joinKey(at, name))
			}
		}
		if key, isReference := asString(held["schema"]); isReference && !slices.Contains(seen, key) {
			visit(referenceOf(held, resolve), at, append(append([]string{}, seen...), key), owner)
		}
		childrenOf(held, func(child any, name string, many string) bool {
			childAt := childPath(at, name, many)
			childOwner := owner
			if name != "" || many == "*" {
				childOwner = &at
			}
			visit(child, childAt, seen, childOwner)
			return true
		})
	}
	visit(object, "", nil, nil)
	// An optional object left with no values once read is not there, so each field inside one
	// decides whether its own fields are asked for, at every depth.
	holdsObjectField := func(field any) bool {
		target := asMap(field)
		if target != nil {
			if _, isReference := target["schema"].(string); isReference {
				target = asMap(referenceOf(target, resolve))
			}
		}
		_, hasOneOf := asList(target["oneOf"])
		return target != nil && (target["type"] == "object" || asMap(target["properties"]) != nil || hasOneOf)
	}
	var ownFields func(current any, seen []string, found *orderedSet)
	ownFields = func(current any, seen []string, found *orderedSet) {
		held := asMap(current)
		if held == nil {
			return
		}
		if key, isReference := asString(held["schema"]); isReference {
			if !slices.Contains(seen, key) {
				ownFields(referenceOf(held, resolve), append(append([]string{}, seen...), key), found)
			}
			return
		}
		for _, name := range sortedKeys(asMap(held["properties"])) {
			found.add(name)
		}
		// An open object can require a key it does not list.
		required, _ := asList(held["required"])
		for _, item := range required {
			if name, isText := item.(string); isText {
				found.add(name)
			}
		}
		branches, _ := asList(held["oneOf"])
		for _, branch := range branches {
			ownFields(branch, seen, found)
		}
	}
	var inside func(current any, at string, seen []string, found *orderedSet)
	inside = func(current any, at string, seen []string, found *orderedSet) {
		held := asMap(current)
		if held == nil {
			return
		}
		if key, isReference := asString(held["schema"]); isReference {
			if !slices.Contains(seen, key) {
				inside(referenceOf(held, resolve), at, append(append([]string{}, seen...), key), found)
			}
			return
		}
		childrenOf(held, func(child any, name string, many string) bool {
			path := childPath(at, name, many)
			if name != "" || many != "" {
				found.add(path)
			}
			inside(child, path, seen, found)
			return true
		})
	}
	var optionals func(current any, at string, seen []string)
	optionals = func(current any, at string, seen []string) {
		held := asMap(current)
		if held == nil {
			return
		}
		if key, isReference := asString(held["schema"]); isReference {
			if !slices.Contains(seen, key) {
				optionals(referenceOf(held, resolve), at, append(append([]string{}, seen...), key))
			}
			return
		}
		childrenOf(held, func(child any, name string, many string) bool {
			path := childPath(at, name, many)
			// An object the parent always requires is there whatever its fields hold, so they decide
			// nothing about it, unless a mutation can change what the parent requires.
			always := false
			if required, _ := asList(held["required"]); name != "" && !rewritten[at] {
				for _, each := range required {
					always = always || each == name
				}
				always = always && !takesNull(child, resolve, map[uintptr]bool{})
			}
			if name != "" && !always && holdsObjectField(child) {
				own := &orderedSet{}
				ownFields(child, seen, own)
				found := &orderedSet{}
				inside(child, path, seen, found)
				for _, read := range found.list {
					for _, field := range own.list {
						add(read, joinKey(path, field))
					}
				}
			}
			optionals(child, path, seen)
			return true
		})
	}
	optionals(object, "", nil)
	// Entries judge no shape themselves, so one pass over what the rest can change is enough.
	shaped := make(map[string]map[string]bool, len(index))
	for changed, fields := range index {
		held := make(map[string]bool, len(fields.list))
		for _, field := range fields.list {
			held[field] = true
		}
		shaped[changed] = held
	}
	for _, entry := range entries {
		for _, read := range entry.reads {
			add(read, entry.target)
		}
		for changed, fields := range shaped {
			for _, read := range entry.reads {
				if fields[read] {
					add(changed, entry.target)
					break
				}
			}
		}
	}
	// Rules read an excluded field as absent, so what decides that decides what they answer too,
	// through as many fields as exclude one another in turn.
	size := func() int {
		total := 0
		for _, fields := range index {
			total += len(fields.list)
		}
		return total
	}
	for before := -1; len(hides) > 0 && before != size(); {
		before = size()
		for _, each := range hides {
			reads := make([]string, 0, len(index))
			for read := range index {
				reads = append(reads, read)
			}
			sort.Strings(reads)
			for _, read := range reads {
				if read == each.field || strings.HasPrefix(read, each.field+".") || strings.HasPrefix(read, each.field+"[]") {
					for _, target := range append([]string{}, index[read].list...) {
						add(each.by, target)
					}
				}
			}
		}
	}
	listed := make(map[string][]string, len(index))
	for read, targets := range index {
		listed[read] = targets.list
	}
	return listed
}

// canonicalRead gives a path as readsOf writes it, with [] for every index.
func canonicalRead(steps []step) string {
	general := make([]step, len(steps))
	for at, each := range steps {
		if each.kind == stepIndex {
			each = step{kind: stepItems}
		}
		general[at] = each
	}
	return formatSteps(general)
}

// placeDependent gives a dependent's path for a form library, by the row and the key of the field
// that changed where the two share a list or an open object, so a row's dependents are that row's:
// items[].price for items.2.room is items.2.price, and labels.*.note for labels.nl.text is
// labels.nl.note. What they do not share keeps [] and *. read is what the change was found by, as
// readsOf writes it.
func placeDependent(dependent string, read string, changed []step) string {
	steps := parsePath(dependent)
	readSteps := parsePath(read)
	for at := 0; at < len(steps) && at < len(changed) && at < len(readSteps); at++ {
		if steps[at].kind != readSteps[at].kind || (steps[at].kind == stepKey && steps[at].key != readSteps[at].key) {
			break
		}
		steps[at] = changed[at]
	}
	return formatSteps(steps)
}

// Progress is what a form has yet to fill: every field required now, and those of them without a value.
type Progress struct {
	// Required are the fields required now, by dots with each row's index, such as guests.1.email.
	Required []string `json:"required"`
	// Missing are those of them without a value.
	Missing []string `json:"missing"`
}

func isEmptyList(value any) bool {
	list, isList := value.([]any)
	return isList && len(list) == 0
}

// isChoice reports whether a value is one of a field's choices now, or the field has none. A list of
// choices is, while one of its items still is.
func isChoice(field any, value any, resolve resolver) bool {
	options := optionsOf(field, resolve)
	if len(options) == 0 {
		return true
	}
	offered := func(item any) bool {
		for _, option := range options {
			if same(option.Value, item) {
				return true
			}
		}
		return false
	}
	if list, isList := value.([]any); isList {
		for _, item := range list {
			if offered(item) {
				return true
			}
		}
		return false
	}
	return offered(value)
}

// progressOf gives the fields required now in a value, by dots with each row's index, with each
// node's matching mutations applied for the value at it, inside the objects, open keys and rows the
// value holds, and those of them without a value. A field that is absent is not there, as validation reads it.
func progressOf(object any, value any, adjust adjustFunc, resolve resolver, read reader) Progress {
	progress := Progress{Required: []string{}, Missing: []string{}}
	// seen is the schemas followed at this place in the value, which going deeper into it starts
	// again, so a schema that holds itself counts at every depth, as far as validating follows one.
	var visit func(current any, at string, value any, depth int, seen []string)
	visit = func(current any, at string, value any, depth int, seen []string) {
		if depth > maxReferenceDepth {
			return
		}
		resolved := adjust(current, value)
		followed := append([]string{}, seen...)
		for {
			reference := asMap(resolved)
			key, isReference := asString(reference["schema"])
			if !isReference {
				break
			}
			if slices.Contains(followed, key) {
				return
			}
			followed = append(followed, key)
			resolved = adjust(referenceOf(reference, resolve), value)
		}
		resolvedNode := asMap(resolved)
		// The variant the value says it is, or the branch that takes it, such as a nullable object's.
		if resolvedNode != nil {
			var branch any
			if variant := variantFor(resolvedNode, value, resolve); variant != nil {
				branch = variant
			} else if _, isOneOf := asList(resolvedNode["oneOf"]); isOneOf {
				branch = soleBranch(resolvedNode, value, resolve)
			}
			if branch != nil {
				visit(branch, at, value, depth, followed)
				return
			}
		}
		if resolvedNode == nil {
			return
		}
		if list, isList := asList(value); isList {
			if resolvedNode["items"] == nil {
				return
			}
			for index, item := range list {
				visit(resolvedNode["items"], joinPaths(at, strconv.Itoa(index)), item, depth+1, nil)
			}
			return
		}
		values := asMap(value)
		if values == nil {
			return
		}
		properties := asMap(resolvedNode["properties"])
		keys := requiredKeys(resolvedNode, values)
		asked := map[string]bool{}
		for _, need := range keys {
			asked[need.key] = true
			field := properties[need.key]
			// An object is no field to fill: its own required fields are, below.
			if isExcluded(field) || holdsObject(field, resolve) {
				continue
			}
			path := joinKey(at, need.key)
			progress.Required = append(progress.Required, path)
			given, found := values[need.key]
			// The choices it has now, such as those a lookup by another field gives.
			choices := field
			if held := asMap(field); read != nil && held != nil && len(readKeywords(held)) > 0 {
				choices = describeKeywords(held, read, value)
			}
			if !found || isEmptyList(given) || !isChoice(choices, given, resolve) {
				progress.Missing = append(progress.Missing, path)
			}
		}
		// A required object nothing was entered for counts what it asks for.
		for _, name := range sortedKeys(properties) {
			field := properties[name]
			if given, found := values[name]; found {
				visit(field, joinKey(at, name), given, depth+1, nil)
			} else if asked[name] && !isExcluded(field) && holdsObject(field, resolve) {
				visit(field, joinKey(at, name), map[string]any{}, depth+1, followed)
			}
		}
		if additional := asMap(resolvedNode["additionalProperties"]); additional != nil {
			for _, name := range sortedKeys(values) {
				if _, listed := properties[name]; !listed {
					visit(additional, joinKey(at, name), values[name], depth+1, nil)
				}
			}
		}
	}
	visit(object, "", value, 0, nil)
	return progress
}

// outsideReads is what a schema reads from outside its value: conditions to answer, and sources to read.
type outsideReads struct {
	conditions []any
	sources    []map[string]any
}

// outsideSources collects the parts of a source that read outside the value: an attribute or a variable, and a lookup's table and key.
func outsideSources(source any, into *[]map[string]any) {
	object := asMap(source)
	if object == nil {
		return
	}
	if _, isInput := object["input"].(string); isInput {
		return
	}
	if lookup := asMap(object["lookup"]); lookup != nil {
		if asMap(lookup["table"]) == nil {
			outsideSources(lookup, into)
		}
		outsideSources(object["key"], into)
		return
	}
	*into = append(*into, object)
}

// outsideLeaves collects the leaves of conditions that read outside the value, each alone, and the sources compared with it.
func outsideLeaves(conditions any, reads *outsideReads) {
	tree := conditionTree(conditions)
	if tree == nil {
		return
	}
	if list, isList := asList(tree); isList {
		for _, each := range list {
			outsideLeaves(each, reads)
		}
		return
	}
	if text, isText := tree.(string); isText {
		if text != "*" {
			reads.conditions = append(reads.conditions, text)
		}
		return
	}
	object := asMap(tree)
	if object == nil {
		return
	}
	grouped := false
	for _, group := range []string{"and", "or", "not"} {
		if _, found := object[group]; found {
			grouped = true
			outsideLeaves(object[group], reads)
		}
	}
	if grouped {
		return
	}
	from := object["valueFrom"]
	if _, isInput := object["input"].(string); isInput {
		// The value's own side is the input, so only the other side reads outside.
		outsideSources(from, &reads.sources)
		return
	}
	if side := asMap(from); side != nil {
		if _, isInput := side["input"].(string); isInput {
			// Compared with a field, so what the leaf's own side reads is what can change.
			if attribute, isText := object["attribute"].(string); isText {
				reads.sources = append(reads.sources, map[string]any{"attribute": attribute})
			} else if variable, isText := object["variable"].(string); isText {
				source := map[string]any{"variable": variable, "path": object["path"]}
				if feature, found := object["feature"]; found {
					source["feature"] = feature
				}
				reads.sources = append(reads.sources, source)
			}
			return
		}
	}
	reads.conditions = append(reads.conditions, object)
}

// outsideReadsOf gives what a schema reads from outside its value, at any depth, through references and
// what its mutations write: the leaves of its mutations' and issue entries' conditions, each alone, and
// every attribute, variable or table its keywords, defaults and entries' params read. Answering them
// tells whether the same value could validate otherwise, without the context itself.
func outsideReadsOf(object any, resolve resolver) outsideReads {
	reads := outsideReads{}
	seen := map[uintptr]bool{}
	var collect func(each node) bool
	collect = func(each node) bool {
		if seen[identity(each)] {
			return false
		}
		seen[identity(each)] = true
		for _, keyword := range readKeywords(each) {
			outsideSources(each[keyword], &reads.sources)
		}
		if isDefaultRead(each) {
			outsideSources(child(each["annotations"], "default"), &reads.sources)
		}
		for _, name := range []string{"mutations", "issues"} {
			list, _ := asList(each[name])
			for _, item := range list {
				entry := asMap(item)
				if entry == nil {
					continue
				}
				outsideLeaves(entry["conditions"], &reads)
				params := asMap(entry["params"])
				for _, key := range sortedKeys(params) {
					outsideSources(params[key], &reads.sources)
				}
			}
		}
		for _, written := range writesOf(each, resolve) {
			if asMap(written.written.part) != nil {
				someNode(written.written.part, resolve, collect)
			}
		}
		return false
	}
	someNode(object, resolve, collect)
	return reads
}
