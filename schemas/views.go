package schemas

import (
	"slices"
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
	// inBranch is whether the field is one branch's of the object's oneOf, so choosing another takes it away.
	inBranch bool
	// past are the schemas its path goes past, each with the field that references it.
	past []pastNode
}

// addsItem reports whether an operation writes one item into a list, where the others write what their
// path names.
func addsItem(op any) bool { return op == "append" || op == "prepend" || op == "appendUnique" }

// writtenBy follows an operation's path through properties, items and references to the field it writes into.
func writtenBy(operation node, object node, resolve resolver) written {
	path, _ := asList(operation["path"])
	result := written{before: object}
	index, entered := 0, false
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
			result.inBranch, entered = entered, false
			index += 2
		case path[index] == "items":
			result.at += "[]"
			result.before = child(result.before, "items")
			result.inBranch, entered = false, false
			index++
		case path[index] == "oneOf" && isPosition && index+2 < len(path):
			// A branch's fields sit where the node's do. A whole branch is a change to the list.
			branches, _ := asList(child(result.before, "oneOf"))
			result.before = nil
			if position >= 0 && int(position) < len(branches) && position == float64(int(position)) {
				result.before = branches[int(position)]
			}
			entered = true
			index += 2
		default:
			break follow
		}
	}
	result.rest = path[index:]
	part := operation["value"]
	if addsItem(operation["op"]) {
		part = []any{part}
	}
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
