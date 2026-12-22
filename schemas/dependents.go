package schemas

import (
	"slices"
	"strings"
)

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
	if listsFields(w) {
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

// listsFields reports whether an operation writes into required or dependentRequired, so the fields it
// names are asked for or not, and no more.
func listsFields(w written) bool {
	if len(w.rest) == 0 {
		return false
	}
	keyword, _ := w.rest[0].(string)
	return keyword == "required" || keyword == "dependentRequired"
}

// isInside reports whether a path as readsOf writes it leads inside what another does.
func isInside(path string, around string) bool {
	return len(path) > len(around) && (path[len(around)] == '.' || path[len(around)] == '[') && strings.HasPrefix(path, around)
}

// pathIndex is the fields to validate again, by what the field that changed is read as, in the order
// each was first found.
type pathIndex struct {
	keys []string
	sets map[string]*orderedSet
}

func (p *pathIndex) add(read string, target string) {
	targets := p.sets[read]
	if targets == nil {
		if p.sets == nil {
			p.sets = map[string]*orderedSet{}
		}
		targets = &orderedSet{}
		p.sets[read] = targets
		p.keys = append(p.keys, read)
	}
	targets.add(target)
}

func (p *pathIndex) targets(read string) []string {
	if targets := p.sets[read]; targets != nil {
		return targets.list
	}
	return nil
}

// dependents are the fields to validate again when another changes.
type dependents struct {
	index pathIndex
	// reaching are those of them whose rules change inside them too, where the others are only asked
	// for or told of.
	reaching pathIndex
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

// reshapedBy gives a node with the shapes of its oneOf as an operation that writes some leaves them.
func reshapedBy(operation node, w written, resolve resolver) node {
	object := followNode(w.before, resolve, nil)
	shapes, _ := asList(object["oneOf"])
	// The whole list, one shape in the place of another, or one beside the others.
	others := []any{}
	for at, shape := range shapes {
		if operation["op"] == "set" {
			if len(w.rest) < 2 {
				continue
			}
			if position, isPosition := number(w.rest[1]); isPosition && position == float64(at) {
				continue
			}
		}
		others = append(others, shape)
	}
	if list, isList := asList(operation["value"]); isList {
		others = append(others, list...)
	} else {
		others = append(others, operation["value"])
	}
	return merged(object, map[string]any{"oneOf": others})
}

// canHoldObject reports whether a field's rules can take an object, so it can be there with nothing in it.
func canHoldObject(field any, resolve resolver) bool {
	target := asMap(field)
	if _, isReference := target["schema"].(string); isReference {
		target = referenceOf(target, resolve)
	}
	if target == nil {
		return false
	}
	_, hasOneOf := asList(target["oneOf"])
	return target["type"] == "object" || asMap(target["properties"]) != nil || hasOneOf
}

// ownFields collects the names of an object's own fields, its variants' too, and of those it requires,
// since an open object can require a key it does not list.
func ownFields(value any, resolve resolver, listed *orderedSet, required *orderedSet, seen []string) {
	object := asMap(value)
	if object == nil {
		return
	}
	if key, isReference := asString(object["schema"]); isReference {
		if !slices.Contains(seen, key) {
			ownFields(referenceOf(object, resolve), resolve, listed, required, append(slices.Clip(seen), key))
		}
		return
	}
	for _, name := range sortedKeys(asMap(object["properties"])) {
		listed.add(name)
	}
	names, _ := asList(object["required"])
	for _, item := range names {
		if name, isText := item.(string); isText {
			required.add(name)
		}
	}
	branches, _ := asList(object["oneOf"])
	for _, branch := range branches {
		ownFields(branch, resolve, listed, required, seen)
	}
}

// pathsInside collects the path of everything inside a node at a place, at every depth.
func pathsInside(value any, at string, resolve resolver, found *orderedSet, seen []string) {
	object := asMap(value)
	if object == nil {
		return
	}
	if key, isReference := asString(object["schema"]); isReference {
		if !slices.Contains(seen, key) {
			pathsInside(referenceOf(object, resolve), at, resolve, found, append(slices.Clip(seen), key))
		}
		return
	}
	childrenOf(object, func(child any, name string, many string) bool {
		path := childPath(at, name, many)
		if name != "" || many != "" {
			found.add(path)
		}
		pathsInside(child, path, resolve, found, seen)
		return true
	})
}

// dependentsOf gives which fields, relative to a node, to validate again when another changes: for
// each field the conditions of a mutation or an issue entry read, at any depth and through
// references, the fields that mutation changes and the field that entry reports at, whether its
// conditions match now or not, as readsOf writes paths. An entry's params read too, since its
// message words what they read. An entry also waits while a field it reads, or its own, is malformed,
// so what can change the rules there changes the entry's answer, and any rule reads an excluded field
// as absent.
func dependentsOf(object any, resolve resolver) *dependents {
	found := &dependents{}
	index, reaching := &found.index, &found.reaching
	type issueRead struct {
		reads  []string
		target string
	}
	var entries []issueRead
	// The fields a field excludes or asks for, by that field.
	type decision struct {
		by, field string
		excludes  bool
	}
	var decides []decision
	// The places that hold an object, which is there once it is asked for, even with no value in it,
	// and the fields it then requires.
	objects := map[string][]string{}
	// The places whose required a mutation writes, and those it writes whole, which can change what
	// an object always requires.
	rewritten := map[string]bool{}
	// The fields mutations require in an object, by the object's place.
	brought := map[string][]string{}
	// What mutations write, by its place, and the fields they write whole, which the schema need not list.
	type written struct {
		at   string
		part any
	}
	type whole struct {
		at, owner string
		inBranch  bool
	}
	var parts []written
	var wholes []whole
	// The field that tells an object's variants apart, by the object's place.
	telling := map[string]string{}
	add := func(read string, target string, reaches bool) {
		if target == "" || target == read {
			return
		}
		index.add(read, target)
		if reaches {
			reaching.add(read, target)
		}
	}
	// A field told of what is inside it is a dependent of itself, so a change inside finds it.
	addSelf := func(target string) {
		if target != "" {
			index.add(target, target)
		}
	}
	reaches := func(read string, target string) bool {
		targets := reaching.sets[read]
		return targets != nil && targets.has[target]
	}
	// Choosing another variant takes away the fields of the one before.
	takesAway := func(by string, field string) {
		add(by, field, true)
		decides = append(decides, decision{by: by, field: field, excludes: true})
	}
	choose := func(held node, at string) {
		variants := variantsOf(held, resolve)
		// Items that repeat, and a value that fits no shape or several, are told at the list and the choice.
		if held["uniqueItems"] == true || (variants == nil && nonNullBranch(held, resolve, nil) == nil) {
			addSelf(at)
		}
		if variants == nil {
			return
		}
		by := joinKey(at, variants.key)
		telling[at] = by
		for _, branch := range variants.branches {
			for _, name := range sortedKeys(asMap(branch.node["properties"])) {
				takesAway(by, joinKey(at, name))
			}
		}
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
				inputsOfSource(held[keyword], func(path string) { add(joinDots(*owner, path), at, false) })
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
			part, place := each.written.part, joinPaths(at, each.written.at)
			isWhole := len(each.written.rest) == 0
			requires := !isWhole && each.written.rest[0] == "required"
			// A field written whole, or in another variant, is excluded, or not, as what is written says.
			excludes := isWhole || each.written.rest[0] == "oneOf" ||
				(asMap(part) != nil && someNode(part, resolve, func(one node) bool { return has(one, "excluded") }))
			if isWhole || requires {
				rewritten[place] = true
			}
			parts = append(parts, written{at: place, part: part})
			if isWhole && each.written.hasOwner {
				wholes = append(wholes, whole{at: place, owner: joinPaths(at, each.written.owner), inBranch: each.written.inBranch})
			}
			names := brought[place]
			namesIn(child(part, "required"), &names)
			brought[place] = names
			inside := !listsFields(each.written)
			inputsOf(each.mutation["conditions"], func(path string) {
				by := join(path)
				for _, field := range fields {
					target := joinPaths(at, field)
					add(by, target, inside)
					if excludes || requires {
						decides = append(decides, decision{by: by, field: target, excludes: excludes})
					}
				}
			})
			// What it writes reads once the mutation matches, as what the node holds does.
			visit(part, place, seen, ownerOf(at, each.written, owner))
			if !isWhole && each.written.rest[0] == "oneOf" && each.operation["op"] != "remove" {
				choose(reshapedBy(each.operation, each.written, resolve), place)
			}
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
		choose(held, at)
		dependent := asMap(held["dependentRequired"])
		for _, trigger := range sortedKeys(dependent) {
			names := []string{}
			namesIn(dependent[trigger], &names)
			by := joinKey(at, trigger)
			for _, name := range names {
				add(by, joinKey(at, name), false)
				decides = append(decides, decision{by: by, field: joinKey(at, name)})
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
	for _, each := range wholes {
		if by, told := telling[each.owner]; told && each.inBranch {
			takesAway(by, each.at)
		}
	}
	added := &orderedSet{}
	for _, each := range wholes {
		added.add(each.at)
	}
	for _, each := range parts {
		pathsInside(each.part, each.at, resolve, added, nil)
	}
	// An optional object left with no values once read is not there, so each field inside one
	// decides whether its own fields are asked for, at every depth, the fields mutations add too.
	// One its parent always requires is there whatever its fields hold, so they decide nothing.
	optional := func(value any, path string, always bool, seen []string) {
		if !canHoldObject(value, resolve) {
			return
		}
		listed, required := &orderedSet{}, &orderedSet{}
		for _, name := range brought[path] {
			required.add(name)
		}
		ownFields(value, resolve, listed, required, seen)
		// Two variants can each hold a group of one name.
		asked := objects[path]
		for _, name := range required.list {
			asked = append(asked, joinKey(path, name))
		}
		objects[path] = asked
		if always {
			return
		}
		for _, name := range required.list {
			listed.add(name)
		}
		found := &orderedSet{}
		pathsInside(value, path, resolve, found, seen)
		for _, field := range added.list {
			if isInside(field, path) {
				found.add(field)
			}
		}
		fields := make([]string, len(listed.list))
		for index, name := range listed.list {
			fields[index] = joinKey(path, name)
		}
		for _, read := range found.list {
			for _, field := range fields {
				add(read, field, false)
			}
		}
	}
	var optionals func(current any, at string, seen []string)
	optionals = func(current any, at string, seen []string) {
		held := asMap(current)
		if held == nil {
			return
		}
		if key, isReference := asString(held["schema"]); isReference {
			if !slices.Contains(seen, key) {
				optionals(referenceOf(held, resolve), at, append(slices.Clip(seen), key))
			}
			return
		}
		childrenOf(held, func(child any, name string, many string) bool {
			path := childPath(at, name, many)
			// Items, open values and branches are never left out for being empty, and a mutation can
			// change what the parent requires.
			always := name == ""
			if !always && !rewritten[at] {
				required, _ := asList(held["required"])
				always = slices.ContainsFunc(required, func(each any) bool { return each == name }) &&
					!takesNull(child, resolve, map[uintptr]bool{})
			}
			optional(child, path, always, seen)
			optionals(child, path, seen)
			return true
		})
	}
	optionals(object, "", nil)
	for _, each := range parts {
		if added.has[each.at] {
			optional(each.part, each.at, false, nil)
		}
		optionals(each.part, each.at, nil)
	}
	for _, each := range decides {
		if !each.excludes {
			for _, required := range objects[each.field] {
				add(each.by, required, false)
			}
		}
	}
	// Entries judge no shape themselves, so one pass over what the rest can change is enough.
	shaped := index.keys
	for _, entry := range entries {
		for _, read := range entry.reads {
			add(read, entry.target, false)
		}
		addSelf(entry.target)
		waitsFor := append(slices.Clip(entry.reads), entry.target)
		for _, changed := range shaped {
			if slices.ContainsFunc(index.targets(changed), func(field string) bool {
				return slices.ContainsFunc(waitsFor, func(each string) bool {
					return field == each || isInside(field, each) || (isInside(each, field) && reaches(changed, field))
				})
			}) {
				add(changed, entry.target, false)
			}
		}
	}
	// Rules read an excluded field as absent, which changes what holds it too, and an empty object
	// as there only once it is asked for. So what decides either decides what they answer too,
	// through as many fields as decide about one another in turn.
	known := slices.Clone(index.keys)
	for _, each := range decides {
		known = append(known, each.by)
	}
	slices.Sort(known)
	known = slices.Compact(known)
	leads := &pathIndex{}
	for _, each := range decides {
		if each.excludes {
			eachAround(known, each.field, func(read string) { leads.add(each.by, read) })
		} else if _, holds := objects[each.field]; holds {
			if _, isKnown := slices.BinarySearch(known, each.field); isKnown {
				leads.add(each.by, each.field)
			}
		}
	}
	// What each field names before any of this is added, since a walk reaches every step itself.
	own := make(map[string][]string, len(index.keys))
	for _, read := range index.keys {
		own[read] = index.targets(read)
	}
	for _, by := range leads.keys {
		// The list grows with what each read leads to in turn.
		reads := orderedSet{}
		reads.add(by)
		for at := 0; at < len(reads.list); at++ {
			for _, next := range leads.targets(reads.list[at]) {
				reads.add(next)
			}
		}
		for _, read := range reads.list {
			for _, target := range own[read] {
				add(by, target, reaches(read, target))
			}
		}
	}
	return found
}

// eachAround calls back with every read that is a field, holds it or sits inside it, of reads in order.
func eachAround(reads []string, field string, each func(read string)) {
	// What holds the field is one of the paths it starts with.
	for at := 0; at < len(field); at++ {
		if field[at] == '.' || field[at] == '[' {
			if _, found := slices.BinarySearch(reads, field[:at]); found {
				each(field[:at])
			}
		}
	}
	// The field and all inside it sort together, from the field on.
	from, _ := slices.BinarySearch(reads, field)
	for _, read := range reads[from:] {
		if !strings.HasPrefix(read, field) {
			break
		}
		if read == field || isInside(read, field) {
			each(read)
		}
	}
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
// labels.nl.note. What they do not share keeps [] and *. readSteps are those of what the change was
// found by, as readsOf writes it.
func placeDependent(dependent string, readSteps []step, changed []step) string {
	steps := parsePath(dependent)
	for at := 0; at < len(steps) && at < len(changed) && at < len(readSteps); at++ {
		if steps[at].kind != readSteps[at].kind || (steps[at].kind == stepKey && steps[at].key != readSteps[at].key) {
			break
		}
		steps[at] = changed[at]
	}
	return formatSteps(steps)
}
