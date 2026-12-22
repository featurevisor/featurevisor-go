package schemas

import (
	"slices"
	"sync"
	"sync/atomic"
)

// variantBranch is one branch of a oneOf whose branches an object tells apart, with the constant it holds.
type variantBranch struct {
	node  node
	value any
}

// variants are a oneOf whose branches are objects told apart by one field, which holds another constant in each.
type variants struct {
	// key is the field that tells the branches apart, such as method.
	key      string
	branches []variantBranch
}

// knownVariants is what a oneOf's branches came to, kept for the oneOf node until a branch or a constant leads elsewhere.
type knownVariants struct {
	// object is the oneOf node, kept so the address it is found by stays its own.
	object node
	// nodes are what the branches led to, since a reference can lead to another schema in a later datafile.
	nodes []node
	// fixed is whether every branch is written in place, so the nodes it leads to never change.
	fixed bool
	found *variants
	// told is the schema the first branch's telling field leads to, whose rules the choice copies.
	told node
	// at is the edition the constants were last read at, since a field can reference another schema.
	at atomic.Uint64

	mu      sync.Mutex
	settled map[int]node
}

func fieldsOf(object node) node {
	if properties := asMap(object["properties"]); properties != nil {
		return properties
	}
	return node{}
}

// constantAt gives the constant a branch's field holds, and false for a field that holds no one text, number or boolean.
func constantAt(branch node, key string, resolve resolver) (any, bool) {
	field, found := fieldsOf(branch)[key]
	if !found {
		return nil, false
	}
	value, found := followNode(field, resolve, nil)["const"]
	if !found {
		return nil, false
	}
	switch value.(type) {
	case string, bool:
		return value, true
	}
	if _, isNumber := number(value); isNumber {
		return value, true
	}
	return nil, false
}

func findVariants(nodes []node, resolve resolver) *variants {
	branches := make([]node, 0, len(nodes))
	for _, each := range nodes {
		kind, typed := each["type"]
		if asMap(each["properties"]) != nil && (!typed || kind == "object") {
			branches = append(branches, each)
		}
	}
	if len(branches) < 2 || len(branches) != len(nodes) {
		return nil
	}
	// In name order, so every SDK finds the same one. Lint refuses a second.
	names := sortedKeys(fieldsOf(branches[0]))
	for _, key := range names {
		values := make([]any, len(branches))
		distinct := true
		for index, branch := range branches {
			value, ok := constantAt(branch, key, resolve)
			if !ok {
				distinct = false
				break
			}
			for _, earlier := range values[:index] {
				if identical(earlier, value) {
					distinct = false
				}
			}
			values[index] = value
		}
		if !distinct {
			continue
		}
		found := &variants{key: key, branches: make([]variantBranch, len(branches))}
		for index, branch := range branches {
			found.branches[index] = variantBranch{node: branch, value: values[index]}
		}
		return found
	}
	return nil
}

func sameNodes(first []node, second []node) bool {
	if len(first) != len(second) {
		return false
	}
	for index := range first {
		if identity(first[index]) != identity(second[index]) {
			return false
		}
	}
	return true
}

// sameVariants reports whether the same field tells the same branches apart by the same constants.
func sameVariants(first *variants, second *variants) bool {
	if first == nil || second == nil {
		return first == second
	}
	return first.key == second.key && slices.EqualFunc(first.branches, second.branches, func(one variantBranch, other variantBranch) bool {
		return identical(one.value, other.value)
	})
}

func knownOf(object node, resolve resolver) *knownVariants {
	branches, isList := asList(object["oneOf"])
	if !isList {
		return nil
	}
	var nodes []node
	followed := func() []node {
		if nodes == nil {
			nodes = make([]node, len(branches))
			for index, branch := range branches {
				nodes[index] = followNode(branch, resolve, nil)
			}
		}
		return nodes
	}
	find := func(nodes []node) *variants {
		// A branch that is the node itself would be a variant of itself without end, which lint refuses.
		for _, each := range nodes {
			if each != nil && identity(each) == identity(object) {
				return nil
			}
		}
		return findVariants(nodes, resolve)
	}
	// Asked on every validation of the node, so branches written in place, which lead nowhere else, are followed once.
	return resolve.variants(object, func(entry *knownVariants) bool {
		if !entry.fixed && !sameNodes(entry.nodes, followed()) {
			return false
		}
		if at := resolve.edition(); entry.at.Load() != at {
			if !sameVariants(entry.found, find(entry.nodes)) || identity(entry.told) != identity(toldBy(entry.found, resolve)) {
				return false
			}
			entry.at.Store(at)
		}
		return true
	}, func() *knownVariants {
		entry := &knownVariants{object: object, fixed: true, settled: map[int]node{}}
		entry.at.Store(resolve.edition())
		entry.nodes = followed()
		for _, branch := range branches {
			entry.fixed = entry.fixed && asMap(branch)["schema"] == nil
		}
		entry.found = find(entry.nodes)
		entry.told = toldBy(entry.found, resolve)
		return entry
	})
}

// toldBy gives the rules of the field that tells the variants apart, as the first branch gives them.
func toldBy(found *variants, resolve resolver) node {
	if found == nil {
		return nil
	}
	return followNode(fieldsOf(found.branches[0].node)[found.key], resolve, nil)
}

// variantsOf gives the variants a node has, or nil for one that has none.
func variantsOf(object node, resolve resolver) *variants {
	if known := knownOf(object, resolve); known != nil {
		return known.found
	}
	return nil
}

// chosen gives the branch a value says it is, or -1 while its field is missing or holds no branch's constant.
func (v *variants) chosen(value any) int {
	given, found := asMap(value)[v.key]
	if !found {
		return -1
	}
	for index, branch := range v.branches {
		if same(branch.value, given) {
			return index
		}
	}
	return -1
}

// choiceOf gives the field that tells the variants apart, as a form offers it: a choice of every
// variant, with what each branch's annotations say about it, under what the node itself says of the
// field beside its oneOf.
func choiceOf(object node, found *variants, resolve resolver) any {
	shared := child(object["properties"], found.key)
	if own := asMap(shared); own != nil && (has(own, "schema") || has(own, "enum")) {
		return shared
	}
	branches, _ := asList(object["oneOf"])
	options := node{}
	for index, branch := range found.branches {
		said := merged(annotationsOf(branches[index], resolve, nil))
		delete(said, "order")
		if len(said) > 0 {
			name, isText := branch.value.(string)
			if !isText {
				name = stringify(branch.value)
			}
			options[name] = said
		}
	}
	own := merged(shared)
	values := make([]any, len(found.branches))
	for index, branch := range found.branches {
		values[index] = branch.value
	}
	// Followed, since a reference left in would lead to the first branch's constant for every branch.
	first := fieldsOf(found.branches[0].node)[found.key]
	rules := toldBy(found, resolve)
	messages := merged(rules["messages"], child(first, "messages"))
	choice := merged(rules, map[string]any{"messages": messages}, own, map[string]any{
		"enum":        values,
		"annotations": merged(map[string]any{"options": options}, own["annotations"]),
	})
	delete(choice, "const")
	return choice
}

// listed joins two lists, passing over anything that is not one.
func listed(first any, second any) []any {
	result := []any{}
	if list, ok := asList(first); ok {
		result = append(result, list...)
	}
	if list, ok := asList(second); ok {
		result = append(result, list...)
	}
	return result
}

// settleVariant gives a node with one of its branches, or none, as one object: the shared fields, then the branch's own.
func settleVariant(object node, found *variants, index int, resolve resolver) node {
	branch := node{}
	if index != -1 {
		branch = found.branches[index].node
	}
	maps := func(keyword string) node { return merged(object[keyword], branch[keyword]) }
	order := listed(child(object["annotations"], "order"), child(branch["annotations"], "order"))
	required := listed([]any{found.key}, listed(object["required"], branch["required"]))
	unique := make([]any, 0, len(required))
	for _, key := range required {
		repeated := false
		for _, earlier := range unique {
			repeated = repeated || identical(earlier, key)
		}
		if !repeated {
			unique = append(unique, key)
		}
	}
	properties := maps("properties")
	properties[found.key] = choiceOf(object, found, resolve)
	annotations := merged(object["annotations"])
	if len(order) > 0 {
		annotations["order"] = order
	}
	settled := node{
		"type":        "object",
		"properties":  properties,
		"required":    unique,
		"annotations": annotations,
	}
	// Nobody can say which keys are extra before a variant is chosen.
	if index == -1 {
		settled["additionalProperties"] = true
		settled[unchosenKey] = true
	} else if additional := branch["additionalProperties"]; additional != nil {
		settled["additionalProperties"] = additional
	} else if additional := object["additionalProperties"]; additional != nil {
		settled["additionalProperties"] = additional
	}
	if truthy(object["dependentRequired"]) || truthy(branch["dependentRequired"]) {
		settled["dependentRequired"] = maps("dependentRequired")
	}
	// The node's own messages, mutations and issues apply around its variants, and a branch's inside it.
	for _, keyword := range []string{"oneOf", "messages", "issues"} {
		if value, present := branch[keyword]; present {
			settled[keyword] = value
		}
	}
	if mutations, isList := asList(branch["mutations"]); isList {
		shared := listed([]any{found.key}, object["required"])
		settledMutations := make([]any, len(mutations))
		for position, item := range mutations {
			mutation := merged(item)
			operations, _ := asList(mutation["operations"])
			changed := make([]any, len(operations))
			for at, operation := range operations {
				changed[at] = beside(asMap(operation), object, shared)
			}
			mutation["operations"] = changed
			settledMutations[position] = mutation
		}
		settled["mutations"] = settledMutations
	}
	return settled
}

// truthy reports whether a value is one JavaScript's if would take: anything but null, absent, false, zero and the empty text.
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	}
	if n, isNumber := number(value); isNumber {
		return n != 0 && n == n
	}
	return true
}

// beside gives a branch's operation on the variant it is part of. One that sets or removes a whole
// list or map of the branch's, such as its required, leaves what the node shares in place, and
// says which keys are its own.
func beside(operation node, object node, required []any) any {
	op, _ := operation["op"].(string)
	path, isList := asList(operation["path"])
	if !isList || len(path) != 1 || (op != "set" && op != "remove") {
		return operation
	}
	keyword, _ := path[0].(string)
	value := operation["value"]
	switch keyword {
	case "required":
		own := []any{}
		if list, isList := asList(value); isList {
			own = list
		}
		return node{"op": "set", "path": operation["path"], "value": append(append([]any{}, required...), own...), "own": own}
	case "properties", "dependentRequired":
		keys := sortedKeys(asMap(value))
		own := make([]any, len(keys))
		for index, key := range keys {
			own[index] = key
		}
		return node{"op": "set", "path": operation["path"], "value": merged(object[keyword], value), "own": own}
	}
	return operation
}

// unchosenKey marks the node of a variant no value has chosen yet, whose additionalProperties says only
// that nobody can tell an extra key yet, not that any key is a field.
const unchosenKey = "\x00unchosen"

func isUnchosen(object node) bool { return object[unchosenKey] == true }

func settledAt(object node, entry *knownVariants, index int, resolve resolver) node {
	entry.mu.Lock()
	settled, found := entry.settled[index]
	entry.mu.Unlock()
	if found {
		return settled
	}
	settled = settleVariant(object, entry.found, index, resolve)
	entry.mu.Lock()
	if earlier, raced := entry.settled[index]; raced {
		settled = earlier
	} else {
		entry.settled[index] = settled
	}
	entry.mu.Unlock()
	return settled
}

// variantFor gives a node with variants as one object for a value: its shared fields with those of
// the variant the value says it is, and with none of any variant before it says. It gives nil for a
// node without variants. The same object each time, so what is compiled from it is kept.
func variantFor(object node, value any, resolve resolver) node {
	entry := knownOf(object, resolve)
	if entry == nil || entry.found == nil {
		return nil
	}
	return settledAt(object, entry, entry.found.chosen(value), resolve)
}

// variantWith gives the first variant that has a field the variants do not share, for a path no value has chosen one for.
func variantWith(object node, key string, resolve resolver) node {
	entry := knownOf(object, resolve)
	if entry == nil || entry.found == nil {
		return nil
	}
	index := slices.IndexFunc(entry.found.branches, func(branch variantBranch) bool {
		_, own := fieldsOf(branch.node)[key]
		return own
	})
	return settledAt(object, entry, index, resolve)
}

// ofVariant reports whether a field belongs to one of a node's variants, rather than to them all.
func ofVariant(object node, key string, resolve resolver) bool {
	found := variantsOf(object, resolve)
	if found == nil {
		return false
	}
	for _, branch := range found.branches {
		if _, own := fieldsOf(branch.node)[key]; own {
			return true
		}
	}
	return false
}

// strayFields gives the fields a value holds that belong only to variants it is not, such as a card's on a bank transfer.
func strayFields(object node, value any, resolve resolver) []string {
	found := variantsOf(object, resolve)
	values := asMap(value)
	if found == nil || values == nil {
		return nil
	}
	own := fieldsOf(variantFor(object, value, resolve))
	stray := []string{}
	for _, key := range sortedKeys(values) {
		if _, mine := own[key]; !mine && ofVariant(object, key, resolve) {
			stray = append(stray, key)
		}
	}
	return stray
}
