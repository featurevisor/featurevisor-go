package schemas

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// run is one validation: where issues go and how they are worded.
type run struct {
	schema    string
	issues    []Issue
	sources   sources
	translate func(issue Issue, info *MessageInfo) string
	// trial counts oneOf branches, only noting whether a branch failed, without wording anything.
	trial  bool
	failed bool
	// shapes are the paths of the issues of shape found so far, which hold back the issues entries that read them.
	shapes [][]any
	// depth counts the references the walk follows at this point, which only a value nested as deep can need.
	depth int
	// match answers conditions in the schema's package evaluation, with the context its modules leave.
	match matcher
	// scope is the evaluation a validation answers in, whose Err says a condition failed it: the value
	// then fails closed whatever the rules find, so no issue is kept or worded, and no application code
	// runs for one. Its zero value, in a read, never fails.
	scope featurevisor.PackageEvaluationScope
}

// matcher answers a schema's conditions in its package evaluation, with input leaves reading the value at the node.
type matcher func(conditions any, input featurevisor.ConditionReader) bool

func (r *run) trialRun() *run {
	return &run{schema: r.schema, sources: r.sources, translate: r.translate, trial: true, depth: r.depth, match: r.match}
}

// position is where validation is in a value: its path, its message path and the schema messages around it.
type position struct {
	path []any
	lookup
}

// validator is a compiled schema node.
type validator func(value any, r *run, at position)

func noValidator(any, *run, position) {}

// resolver gives the schemas of the current datafile by key, compiled.
type resolver interface {
	resolve(key string) (node, validator, bool)
	// node gives a schema's node without compiling it, for what reads a node: references, annotations and messages.
	node(key string) node
	referenceTooDeep(schema string)
	unsupportedPattern(pattern string)
	mutationFailed(schema string, err error)
}

// maxReferenceDepth is the most references a validation follows inside one another, which limits how
// deep a value can nest through them: a tree whose nodes each reference the tree's schema can be 128
// levels deep. A loop of references at one value, which lint rejects, reaches the limit too. Past it,
// the walk fails closed.
const maxReferenceDepth = 128

// shapeCodes are issues after which an object's issues could not trust the values they compare,
// format among them, since the operators that read timestamps and versions cannot compare a value
// that is neither.
var shapeCodes = map[Code]bool{
	CodeType: true, CodeRequired: true, CodeEnum: true, CodeConst: true,
	CodeAdditionalProperties: true, CodeOneOf: true, CodeSchemaNotFound: true, CodeFormat: true,
}

func report(r *run, at position, code Code, params map[string]any) {
	reportOwn(r, at, code, params, "")
}

// reportOwn reports an issue at a position, worded by a check in code's own message when it has one.
func reportOwn(r *run, at position, code Code, params map[string]any, ownMessage string) {
	r.failed = true
	if shapeCodes[code] {
		r.shapes = append(r.shapes, at.path)
	}
	if r.trial || r.scope.Err() != nil {
		return
	}
	// The field's title, so a message can say {title} is required.
	if at.title != "" {
		withTitle := make(map[string]any, len(params)+1)
		for key, value := range params {
			withTitle[key] = value
		}
		withTitle["title"] = at.title
		params = withTitle
	}
	message := chooseMessage(code, params, at, r.sources, ownMessage)
	r.issues = append(r.issues, Issue{Message: message, Path: append([]any{}, at.path...), Code: code, Params: params, Schema: r.schema})
}

// translateIssues hands each issue from an index on to the application's Translate, the last step of
// its wording, once mutations have named theirs, so a translator sees Mutation too.
func translateIssues(r *run, from int) {
	if r.translate == nil || r.scope.Err() != nil {
		return
	}
	for index := from; index < len(r.issues); index++ {
		if translated := r.translate(r.issues[index], r.sources.info); translated != "" {
			r.issues[index].Message = translated
		}
	}
}

// annotationsOf gives a node's annotations, over those of the schema it references, so the reference's own win.
func annotationsOf(value any, resolve resolver, seen map[string]bool) map[string]any {
	object := asMap(value)
	if object == nil {
		return nil
	}
	own := asMap(object["annotations"])
	schema, isReference := asString(object["schema"])
	if !isReference || seen[schema] {
		return own
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	seen[schema] = true
	referenced := annotationsOf(resolve.node(schema), resolve, seen)
	if referenced != nil && own != nil {
		merged := make(map[string]any, len(referenced)+len(own))
		for key, item := range referenced {
			merged[key] = item
		}
		for key, item := range own {
			merged[key] = item
		}
		return merged
	}
	if own != nil {
		return own
	}
	return referenced
}

func titleOf(value any, resolve resolver) string {
	title, _ := annotationsOf(value, resolve, nil)["title"].(string)
	return title
}

// optionEntry gives what an enum's options annotation says about one value, keyed by the value, or its JSON text.
func optionEntry(object node, value any) map[string]any {
	options := asMap(asMap(object["annotations"])["options"])
	if options == nil {
		return nil
	}
	key, isText := value.(string)
	if !isText {
		key = stringify(value)
	}
	return asMap(options[key])
}

func putTitles(params map[string]any, entries []map[string]any) {
	titles := make([]any, 0, len(entries))
	for _, entry := range entries {
		title, ok := entry["title"].(string)
		if !ok {
			return
		}
		titles = append(titles, title)
	}
	if len(titles) > 0 {
		params["titles"] = titles
	}
}

// ownScopes adds the schema messages around a field: its own node's, and a referenced schema's root's.
func ownScopes(value any, base int, resolve resolver, scopes []scope, seen map[string]bool) []scope {
	object := asMap(value)
	if object == nil {
		return scopes
	}
	if messages := asMap(object["messages"]); messages != nil {
		scopes = append(scopes, scope{messages: messages, base: base})
	}
	if schema, ok := asString(object["schema"]); ok && !seen[schema] {
		if seen == nil {
			seen = map[string]bool{}
		}
		seen[schema] = true
		scopes = ownScopes(resolve.node(schema), base, resolve, scopes, seen)
	}
	return scopes
}

// resolveNode gives the node a reference resolves to, through any chain of references.
func resolveNode(value any, resolve resolver) node {
	// The set of references followed, made only for a node that is one.
	var seen map[string]bool
	current := value
	for {
		object := asMap(current)
		if object == nil {
			return nil
		}
		schema, isReference := asString(object["schema"])
		if !isReference {
			return object
		}
		if seen == nil {
			seen = map[string]bool{}
		} else if seen[schema] {
			return nil
		}
		seen[schema] = true
		target := resolve.node(schema)
		if target == nil {
			return nil
		}
		current = target
	}
}

// branchKinds gives the kinds of value a branch takes, or nil when the branch alone cannot say.
func branchKinds(resolved node) map[string]bool {
	if _, isList := asList(resolved["oneOf"]); isList {
		return nil
	}
	if kind, ok := asString(resolved["type"]); ok && kind != "" {
		if kind == "integer" {
			kind = "number"
		}
		return map[string]bool{kind: true}
	}
	if constant, found := resolved["const"]; found {
		return map[string]bool{kindOf(constant): true}
	}
	if options, ok := asList(resolved["enum"]); ok {
		kinds := map[string]bool{}
		for _, option := range options {
			kinds[kindOf(option)] = true
		}
		return kinds
	}
	return nil
}

// isConstList reports whether a node is a oneOf whose every branch is a const, a list of choices like an enum.
func isConstList(object node, resolve resolver) bool {
	branches, ok := asList(object["oneOf"])
	if !ok || len(branches) == 0 {
		return false
	}
	for _, branch := range branches {
		resolved := resolveNode(branch, resolve)
		if resolved == nil {
			return false
		}
		if _, found := resolved["const"]; !found {
			return false
		}
	}
	return true
}

func compileConstList(object node, resolve resolver) validator {
	branches, _ := asList(object["oneOf"])
	return func(value any, r *run, at position) {
		options := make([]any, len(branches))
		for index, branch := range branches {
			options[index] = resolveNode(branch, resolve)["const"]
		}
		for _, option := range options {
			if same(value, option) {
				return
			}
		}
		entries := make([]map[string]any, len(branches))
		for index, branch := range branches {
			entries[index] = annotationsOf(branch, resolve, nil)
		}
		params := map[string]any{"options": options}
		putTitles(params, entries)
		report(r, at, CodeEnum, params)
	}
}

// oneOfKinds is what a oneOf's branches resolve to now, and the branch that takes each kind of value when no two take the same.
type oneOfKinds struct {
	nodes    []node
	selected map[string]int
	disjoint bool
}

func compileOneOf(object node, resolve resolver) validator {
	if isConstList(object, resolve) {
		return compileConstList(object, resolve)
	}
	branchNodes, _ := asList(object["oneOf"])
	branches := make([]validator, len(branchNodes))
	for index, branch := range branchNodes {
		branches[index] = compileNode(branch, resolve)
	}
	// The kinds each branch takes are read when a branch's reference resolves to another schema, since it can after a datafile change.
	var mu sync.Mutex
	var cached *oneOfKinds
	kindsNow := func() *oneOfKinds {
		nodes := make([]node, len(branchNodes))
		for index, branch := range branchNodes {
			nodes[index] = resolveNode(branch, resolve)
		}
		mu.Lock()
		current := cached
		mu.Unlock()
		if current != nil {
			unchanged := true
			for index, resolved := range nodes {
				unchanged = unchanged && sameMap(current.nodes[index], resolved)
			}
			if unchanged {
				return current
			}
		}
		// Disjoint when every branch can say what it takes and no kind repeats across them.
		current = &oneOfKinds{nodes: nodes, selected: map[string]int{}, disjoint: true}
		for index := 0; current.disjoint && index < len(nodes); index++ {
			kinds := branchKinds(nodes[index])
			if kinds == nil {
				current.disjoint = false
			}
			for kind := range kinds {
				if _, taken := current.selected[kind]; taken {
					current.disjoint = false
				}
				current.selected[kind] = index
			}
		}
		mu.Lock()
		cached = current
		mu.Unlock()
		return current
	}
	return func(value any, r *run, at position) {
		if now := kindsNow(); now.disjoint {
			// The value's type selects a branch, whose own issues are the ones reported.
			if selected, found := now.selected[kindOf(value)]; found {
				branches[selected](value, r, at)
			} else {
				report(r, at, CodeOneOf, map[string]any{"matches": 0})
			}
			return
		}
		matches := 0
		for _, branch := range branches {
			trial := r.trialRun()
			branch(value, trial, at)
			if !trial.failed {
				matches++
			}
		}
		if matches != 1 {
			report(r, at, CodeOneOf, map[string]any{"matches": matches})
		}
	}
}

func numberKeyword(object node, key string) (any, bool) {
	value, found := object[key]
	if !found {
		return nil, false
	}
	_, isNumber := number(value)
	return value, isNumber
}

func compileString(object node, resolve resolver) validator {
	minLength, hasMin := numberKeyword(object, "minLength")
	maxLength, hasMax := numberKeyword(object, "maxLength")
	format, _ := asString(object["format"])
	source, hasPattern := asString(object["pattern"])
	var pattern = compilePatternIf(hasPattern, source)
	return func(value any, r *run, at position) {
		text := value.(string)
		if format == "date-time" {
			if _, ok := featurevisor.ParsePortableTimestamp(text); !ok {
				report(r, at, CodeFormat, map[string]any{"format": format})
			}
		} else if format == "semver" && !featurevisor.IsValidVersion(text) {
			report(r, at, CodeFormat, map[string]any{"format": format})
		}
		if hasMin || hasMax {
			length := codePointLength(text)
			if limit, _ := number(minLength); hasMin && float64(length) < limit {
				report(r, at, CodeMinLength, map[string]any{"minLength": minLength, "length": length})
			}
			if limit, _ := number(maxLength); hasMax && float64(length) > limit {
				report(r, at, CodeMaxLength, map[string]any{"maxLength": maxLength, "length": length})
			}
		}
		if hasPattern {
			if pattern == nil {
				// A pattern RE2 cannot compile fails closed, since no value can be shown to match it.
				resolve.unsupportedPattern(source)
				report(r, at, CodePattern, map[string]any{"pattern": source})
			} else if !pattern.MatchString(text) {
				report(r, at, CodePattern, map[string]any{"pattern": source})
			}
		}
	}
}

func compileNumber(object node) validator {
	minimum, hasMin := numberKeyword(object, "minimum")
	maximum, hasMax := numberKeyword(object, "maximum")
	return func(value any, r *run, at position) {
		n, _ := number(value)
		if limit, _ := number(minimum); hasMin && n < limit {
			report(r, at, CodeMinimum, map[string]any{"minimum": minimum, "value": value})
		}
		if limit, _ := number(maximum); hasMax && n > limit {
			report(r, at, CodeMaximum, map[string]any{"maximum": maximum, "value": value})
		}
	}
}

func compileArray(object node, resolve resolver) validator {
	minItems, hasMin := numberKeyword(object, "minItems")
	maxItems, hasMax := numberKeyword(object, "maxItems")
	var items validator
	if itemsNode, found := object["items"]; found {
		items = compileNode(itemsNode, resolve)
	}
	unique := object["uniqueItems"] == true
	return func(value any, r *run, at position) {
		list := value.([]any)
		if limit, _ := number(minItems); hasMin && float64(len(list)) < limit {
			report(r, at, CodeMinItems, map[string]any{"minItems": minItems, "count": len(list)})
		}
		if limit, _ := number(maxItems); hasMax && float64(len(list)) > limit {
			report(r, at, CodeMaxItems, map[string]any{"maxItems": maxItems, "count": len(list)})
		}
		if unique {
		outer:
			for index := 1; index < len(list); index++ {
				for earlier := 0; earlier < index; earlier++ {
					if same(list[earlier], list[index]) {
						report(r, at, CodeUniqueItems, map[string]any{"index": index})
						break outer
					}
				}
			}
		}
		mpath := appendStrings(at.mpath, "[]")
		for index, item := range list {
			itemAt := position{path: appendPath(at.path, index), lookup: lookup{mpath: mpath, scopes: at.scopes}}
			if items != nil {
				items(item, r, itemAt)
			} else if _, isText := item.(string); !isText {
				// An array without items holds strings only.
				report(r, itemAt, CodeType, map[string]any{"type": "string", "received": kindOf(item)})
			}
		}
	}
}

// missingField is where a missing field's issue sits: at the field, worded by the messages for that field, with its title.
func missingField(path []any, mpath []string, scopes []scope, field any, resolve resolver) position {
	return position{path: path, lookup: lookup{mpath: mpath, scopes: ownScopes(field, len(mpath), resolve, append([]scope{}, scopes...), nil), title: titleOf(field, resolve)}}
}

// untitled is where a key an object has no field for sits, worded by the object's messages, without a title of its own.
func untitled(at position, key string) position {
	return position{path: appendPath(at.path, key), lookup: lookup{mpath: at.mpath, scopes: at.scopes}}
}

func compileObject(object node, resolve resolver) validator {
	properties := asMap(object["properties"])
	compiled := make(map[string]validator, len(properties))
	for key, property := range properties {
		compiled[key] = compileNode(property, resolve)
	}
	required := []string{}
	if list, ok := asList(object["required"]); ok {
		for _, key := range list {
			if text, isText := key.(string); isText {
				required = append(required, text)
			}
		}
	}
	additional, hasAdditional := object["additionalProperties"]
	openKeys := hasAdditional && additional == true
	var compiledAdditional validator
	if asMap(additional) != nil {
		compiledAdditional = compileNode(additional, resolve)
	}
	return func(value any, r *run, at position) {
		values := value.(map[string]any)
		// Each key required lists must be there, whatever properties holds.
		for _, key := range required {
			if _, found := values[key]; found {
				continue
			}
			report(r, missingField(appendPath(at.path, key), appendStrings(at.mpath, key), at.scopes, properties[key], resolve), CodeRequired, map[string]any{"key": key})
		}
		// Keys in a stable order, since Go's maps have none.
		for _, key := range sortedKeys(values) {
			child := values[key]
			if property, found := compiled[key]; found {
				property(child, r, position{path: appendPath(at.path, key), lookup: lookup{mpath: appendStrings(at.mpath, key), scopes: at.scopes}})
			} else if openKeys {
				continue
			} else if compiledAdditional != nil {
				compiledAdditional(child, r, position{path: appendPath(at.path, key), lookup: lookup{mpath: appendStrings(at.mpath, "*"), scopes: at.scopes}})
			} else if properties != nil || hasAdditional {
				// Anything but true or a schema, false included, takes no key beyond properties.
				// An extra key has no field of its own, so the object that rejects it words its issue, without a title.
				report(r, untitled(at, key), CodeAdditionalProperties, map[string]any{"key": key})
			} else if !isPrimitive(child) {
				// Without properties or additionalProperties, an object is flat.
				report(r, untitled(at, key), CodeType, map[string]any{"type": "primitive", "received": kindOf(child)})
			}
		}
	}
}

func typeMatches(kind string, value any) bool {
	switch kind {
	case "string":
		_, ok := value.(string)
		return ok
	case "integer":
		return isInteger(value)
	case "number":
		return isFiniteNumber(value)
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	}
	return true
}

func compileRules(object node, resolve resolver) validator {
	if reference, ok := asString(object["schema"]); ok {
		return func(value any, r *run, at position) {
			if r.depth >= maxReferenceDepth {
				resolve.referenceTooDeep(r.schema)
				report(r, at, CodeRefineError, map[string]any{})
				return
			}
			_, target, found := resolve.resolve(reference)
			if !found {
				report(r, at, CodeSchemaNotFound, map[string]any{"schema": reference})
				return
			}
			r.depth++
			defer func() { r.depth-- }()
			target(value, r, at)
		}
	}
	if _, isList := asList(object["oneOf"]); isList {
		return compileOneOf(object, resolve)
	}
	// A listed timestamp must still be one, so its typed rules run after the value matches.
	var typed validator
	if object["format"] == "date-time" {
		typed = compileTyped(object, resolve)
	}
	if constant, found := object["const"]; found {
		return func(value any, r *run, at position) {
			if !same(value, constant) {
				report(r, at, CodeConst, map[string]any{"const": constant})
			} else if typed != nil {
				typed(value, r, at)
			}
		}
	}
	if options, ok := asList(object["enum"]); ok {
		return func(value any, r *run, at position) {
			for _, option := range options {
				if same(value, option) {
					if typed != nil {
						typed(value, r, at)
					}
					return
				}
			}
			entries := make([]map[string]any, len(options))
			for index, option := range options {
				entries[index] = optionEntry(object, option)
			}
			params := map[string]any{"options": options}
			putTitles(params, entries)
			report(r, at, CodeEnum, params)
		}
	}
	return compileTyped(object, resolve)
}

// compileTyped compiles a node's rules by its type: the type itself, then the keywords that type takes.
func compileTyped(object node, resolve resolver) validator {
	declared, hasType := object["type"]
	kind, _ := asString(declared)
	known := kind == "string" || kind == "integer" || kind == "number" || kind == "boolean" || kind == "array" || kind == "object"
	// A type it does not know, such as "null" or one that is not text, fails every value.
	// With a type, only its own keywords can apply, so only they are compiled.
	var text, numeric, list, keyed validator
	if kind == "" || kind == "string" {
		text = compileString(object, resolve)
	}
	if kind == "" || kind == "integer" || kind == "number" {
		numeric = compileNumber(object)
	}
	if kind == "" || kind == "array" {
		list = compileArray(object, resolve)
	}
	if kind == "" || kind == "object" {
		keyed = compileObject(object, resolve)
	}
	return func(value any, r *run, at position) {
		if hasType && (!known || !typeMatches(kind, value)) {
			report(r, at, CodeType, map[string]any{"type": declared, "received": kindOf(value)})
			return
		}
		switch value.(type) {
		case string:
			if text != nil {
				text(value, r, at)
			}
		case []any:
			if list != nil {
				list(value, r, at)
			}
		case map[string]any:
			if keyed != nil {
				keyed(value, r, at)
			}
		default:
			if _, isNumber := number(value); isNumber && numeric != nil {
				numeric(value, r, at)
			}
		}
	}
}

// readInput gives the value at a dot path inside a value, for input leaves, and whether there is one.
func readInput(value any, path string) (any, bool) {
	current := value
	for _, part := range strings.Split(path, ".") {
		switch v := current.(type) {
		case map[string]any:
			next, found := v[part]
			if !found {
				return nil, false
			}
			current = next
		case []any:
			// A list's own keys are its indexes and its length, as JavaScript reads items.0.name.
			if part == "length" {
				current = float64(len(v))
				continue
			}
			index, err := strconv.Atoi(part)
			if err != nil || strconv.Itoa(index) != part || index < 0 || index >= len(v) {
				return nil, false
			}
			current = v[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func inputReader(value any) featurevisor.ConditionReader {
	return func(path string) (any, bool) { return readInput(value, path) }
}

// ruleOf gives where the rule an issue reports sits in a node's rules, such as
// properties.taxId.pattern, and whether the walk reached it, which it does not
// through a reference or a oneOf.
func ruleOf(rules any, path []any, code Code) ([]any, bool) {
	// A missing or an extra key is a rule of the object around it.
	parent := code == CodeRequired || code == CodeAdditionalProperties
	steps := path
	if parent && len(steps) > 0 {
		steps = steps[:len(steps)-1]
	}
	at := []any{}
	current := rules
	for _, s := range steps {
		object := asMap(current)
		properties := asMap(object["properties"])
		key, isKey := s.(string)
		if _, found := properties[key]; isKey && found {
			at = append(at, "properties", key)
			current = properties[key]
		} else if _, isIndex := s.(int); isIndex && asMap(object["items"]) != nil {
			at = append(at, "items")
			current = object["items"]
		} else if asMap(object["additionalProperties"]) != nil {
			at = append(at, "additionalProperties")
			current = object["additionalProperties"]
		} else {
			return at, false
		}
	}
	switch code {
	case CodeRequired:
		at = append(at, "required")
	case CodeAdditionalProperties:
		at = append(at, "properties", path[len(path)-1])
	default:
		at = append(at, string(code))
	}
	return at, true
}

// reaches reports whether an operation's path reaches a rule, as a prefix of it or, when the rule was reached, beyond it.
func reaches(operation []any, rule []any, whole bool) bool {
	for index := 0; index < len(operation) && index < len(rule); index++ {
		part := operation[index]
		// A selector picks an item by its fields, as any item can.
		if _, isSelector := part.(map[string]any); isSelector {
			continue
		}
		if kindOf(part) != kindOf(rule[index]) || !same(part, rule[index]) {
			return false
		}
	}
	return len(operation) <= len(rule) || whole
}

func hasMutations(object node) bool {
	mutations, _ := asList(object["mutations"])
	return len(mutations) > 0
}

// matchedOf gives the indexes of the mutations an id such as "0,2," names, in order.
func matchedOf(id string) []int {
	matched := []int{}
	for _, part := range strings.Split(id, ",") {
		if index, err := strconv.Atoi(part); err == nil {
			matched = append(matched, index)
		}
	}
	return matched
}

// matchingMutations gives which of a node's mutations match the value at it, as an id such as "0,2,".
func matchingMutations(object node, value any, match matcher) string {
	mutations, _ := asList(object["mutations"])
	// input reads the value at this node, so a mutation in address reads the address's own fields.
	input := inputReader(value)
	var id strings.Builder
	for index, mutation := range mutations {
		if match(asMap(mutation)["conditions"], input) {
			id.WriteString(strconv.Itoa(index))
			id.WriteByte(',')
		}
	}
	return id.String()
}

// mutatedRules gives a node's rules with the mutations an id names applied in order, without mutations.
func mutatedRules(object node, id string) (node, error) {
	mutations, _ := asList(object["mutations"])
	rules := make(map[string]any, len(object))
	for key, value := range object {
		if key != "mutations" {
			rules[key] = value
		}
	}
	var current featurevisor.VariableValue = rules
	for _, index := range matchedOf(id) {
		data, err := json.Marshal(asMap(mutations[index])["operations"])
		if err != nil {
			return nil, err
		}
		var operations []featurevisor.VariableMutationOperation
		if err := json.Unmarshal(data, &operations); err != nil {
			return nil, err
		}
		current, err = featurevisor.ApplyVariableOperations(current, operations)
		if err != nil {
			return nil, err
		}
	}
	result := asMap(current)
	if result == nil {
		return nil, fmt.Errorf("mutations of a schema node must keep it an object")
	}
	return result, nil
}

type variant struct {
	validate validator
	rules    node
	matched  []int
	err      error
}

// compileMutations compiles a node whose rules change under conditions: each
// value is validated against the node with every mutation whose conditions
// match applied, in order. Each combination of matches compiles once and is
// kept for the node. An issue whose rule a matching mutation set or changed
// names the last such mutation.
func compileMutations(object node, resolve resolver) validator {
	mutations, _ := asList(object["mutations"])
	var mu sync.Mutex
	variants := map[string]*variant{}
	return func(value any, r *run, at position) {
		id := matchingMutations(object, value, r.match)
		mu.Lock()
		current := variants[id]
		mu.Unlock()
		if current == nil {
			current = &variant{matched: matchedOf(id)}
			current.rules, current.err = mutatedRules(object, id)
			if current.err == nil {
				current.validate = compileNode(current.rules, resolve)
			}
			mu.Lock()
			variants[id] = current
			mu.Unlock()
		}
		if current.err != nil {
			// Operations the interpreter refuses fail closed: no value can be shown to meet rules nobody can read.
			resolve.mutationFailed(r.schema, current.err)
			report(r, at, CodeRefineError, map[string]any{})
			return
		}
		start := len(r.issues)
		current.validate(value, r, at)
		if len(current.matched) == 0 {
			return
		}
		for index := start; index < len(r.issues); index++ {
			issue := r.issues[index]
			// A mutation inside the node applies last, so its claim stands.
			if issue.Mutation != "" {
				continue
			}
			// An issue entry's issue sits at its own path, so it has no rule to find.
			var rule []any
			var whole bool
			if issue.Code != CodeRefine {
				rule, whole = ruleOf(current.rules, issue.Path[min(len(at.path), len(issue.Path)):], issue.Code)
			}
			for matched := len(current.matched) - 1; matched >= 0; matched-- {
				mutation := asMap(mutations[current.matched[matched]])
				if setsRule(mutation, issue, rule, whole) {
					if key, ok := mutation["key"].(string); ok {
						r.issues[index].Mutation = key
					}
					break
				}
			}
		}
	}
}

// setsRule reports whether a mutation set or changed the rule an issue reports, or, for an issue entry, the node's issues.
func setsRule(mutation map[string]any, issue Issue, rule []any, whole bool) bool {
	operations, _ := asList(mutation["operations"])
	for _, operation := range operations {
		path, ok := asList(asMap(operation)["path"])
		if !ok {
			continue
		}
		if issue.Code == CodeRefine {
			for _, part := range path {
				if part == "issues" {
					return true
				}
			}
		} else if reaches(path, rule, whole) {
			return true
		}
	}
	return false
}

// atOrInside reports whether inner, a path relative to an object, is outer or a path inside it.
func atOrInside(inner []any, outer []string) bool {
	if len(inner) < len(outer) {
		return false
	}
	for index, part := range outer {
		if fmt.Sprint(inner[index]) != part {
			return false
		}
	}
	return true
}

// compileIssues compiles an object's issues: after its own rules, each entry
// whose conditions match reports its issue at its path, with that field's title
// and the messages around it. An entry waits while an issue of shape sits at or
// inside its path, or anywhere in the object for an entry without one, as a
// check in code does, or at or inside a field its conditions read.
func compileIssues(object node, rules validator, resolve resolver) validator {
	entries, _ := asList(object["issues"])
	waits := make([][][]string, len(entries))
	for index, item := range entries {
		entry := asMap(item)
		own := [][]string{{}}
		if path, _ := entry["path"].(string); path != "" {
			own = [][]string{strings.Split(path, ".")}
		}
		if entry != nil {
			inputsOf(entry["conditions"], func(path string) { own = append(own, strings.Split(path, ".")) })
		}
		waits[index] = own
	}
	return func(value any, r *run, at position) {
		before := len(r.shapes)
		rules(value, r, at)
		if _, isObject := value.(map[string]any); !isObject {
			return
		}
		found := make([][]any, 0, len(r.shapes)-before)
		for _, path := range r.shapes[before:] {
			found = append(found, path[len(at.path):])
		}
		input := inputReader(value)
		for index, item := range entries {
			entry := asMap(item)
			if entry == nil || waitsFor(found, waits[index]) || !r.match(entry["conditions"], input) {
				continue
			}
			// The entry's own path, read once with the fields it waits for.
			parts := waits[index][0]
			scopes := append([]scope{}, at.scopes...)
			var field any = object
			for depth, part := range parts {
				field = asMap(resolveNode(field, resolve)["properties"])[part]
				scopes = ownScopes(field, len(at.mpath)+depth+1, resolve, scopes, nil)
			}
			title := at.title
			if len(parts) > 0 {
				title = titleOf(field, resolve)
			}
			path := append([]any{}, at.path...)
			for _, part := range parts {
				path = append(path, part)
			}
			own, _ := entry["message"].(string)
			report(r, position{path: path, lookup: lookup{mpath: appendStrings(at.mpath, parts...), scopes: scopes, title: title, own: own}},
				CodeRefine, map[string]any{"refine": entry["key"]})
		}
	}
}

// waitsFor reports whether an issue of shape sits at or inside one of the paths an entry waits on.
func waitsFor(found [][]any, waits [][]string) bool {
	for _, path := range found {
		for _, wait := range waits {
			if atOrInside(path, wait) {
				return true
			}
		}
	}
	return false
}

// compileNode compiles a schema node into a validator, with its messages and title in scope.
func compileNode(value any, resolve resolver) validator {
	object := asMap(value)
	if object == nil {
		return noValidator
	}
	if hasMutations(object) {
		return compileMutations(object, resolve)
	}
	rules := compileRules(object, resolve)
	if entries, _ := asList(object["issues"]); len(entries) > 0 {
		rules = compileIssues(object, rules, resolve)
	}
	messages := asMap(object["messages"])
	title, _ := asMap(object["annotations"])["title"].(string)
	if messages == nil && title == "" {
		return rules
	}
	return func(input any, r *run, at position) {
		next := at
		if messages != nil {
			next.scopes = append(append([]scope{}, at.scopes...), scope{messages: messages, base: len(at.mpath)})
		}
		// A reference's own title wins over the title of the schema it references.
		if next.title == "" {
			next.title = title
		}
		rules(input, r, next)
	}
}

func compilePatternIf(has bool, source string) interface{ MatchString(string) bool } {
	if !has {
		return nil
	}
	if regex := compilePattern(source); regex != nil {
		return regex
	}
	return nil
}
