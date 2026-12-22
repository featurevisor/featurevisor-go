package schemas

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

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
	// following are the references being followed, each beside how deep in the value it was followed, so one
	// that comes back to its schema at the same value fails at once, rather than after as many steps as its branches multiply to.
	following []followed
	// match answers conditions in the schema's package evaluation, with the context its modules leave.
	match matcher
	// entriesAbove, when set, reports only the issue entries of the objects above this depth, for a
	// field of a view, which judges the entries around it on the whole input and its own below it.
	entriesAbove int
	// matching is the evaluation conditions are asked in, which match is made from when one first is.
	matching featurevisor.PackageEvaluationScope
	// facts are what the schema's rules say of it, worked out once per datafile.
	facts *schemaFacts
	// reading is how the value is read, for a schema that does not read every value as given.
	reading *reading
	// around is the object the field being judged sits in, whose fields a lookup's key can read.
	around any
	// scope is the evaluation a validation answers in, whose Err says a condition failed it: the value
	// then fails closed whatever the rules find, so no issue is kept or worded, and no application code
	// runs for one. Its zero value, in a read, never fails.
	scope featurevisor.PackageEvaluationScope
	// context is what the evaluation's modules left, for the message info made when something needs it.
	context featurevisor.Context
	// changes is the store's count before the evaluation took its context.
	changes uint64
	// trials is what each branch of a oneOf tried said of a value.
	trials map[trialKey]trial
	// entries, when set, has the walk note only where an issue entry reports, without wording anything.
	entries *pathTree
	// ready says the run was set up for its validation, which a failed evaluation may not have reached.
	ready bool
	// at, found and read are what the walk found for the value, kept here so one validation allocates them once.
	at    located
	found bool
	read  any
	// matched are which mutations matched the value at a node, kept so reading the value and judging
	// it, which meet the same nodes and values, ask the conditions once.
	matched  [matchedRoom]matchedMask
	nMatched int
	// pathBuf and mpathBuf are the room a walk's paths grow into, so a field's costs no allocation.
	pathBuf  [pathRoom]any
	mpathBuf [pathRoom]string
}

// matchedRoom is how many nodes and values a run remembers the matching mutations of.
const matchedRoom = 32

// matchedMask is one remembered answer: the node, the value, and the mutations that matched it. The
// addresses it is found by name memory only while it is alive, so the entry holds the node and the value
// (primitive holds a map or a list as it holds a primitive), and neither can be freed and its address
// given to another one while the entry is kept.
type matchedMask struct {
	node      uintptr
	held      node
	key       objectKey
	isObject  bool
	primitive any
	mask      uint64
}

// comparablePrimitive reports whether a value is one that == can compare.
func comparablePrimitive(value any) bool {
	switch value.(type) {
	case nil, string, float64, bool, int, int64, int32, uint, uint64, float32, json.Number:
		return true
	}
	return false
}

// maskFor gives which of a node's mutations, at most 64, match the value at it, asking the
// conditions once for a node and value in a validation.
func (r *run) maskFor(object node, mutations []any, value any) uint64 {
	key, isObject := objectKeyOf(value)
	if !isObject && !comparablePrimitive(value) {
		return matchingMask(mutations, value, r.matcherFunc())
	}
	at := identity(object)
	for index := 0; index < r.nMatched; index++ {
		entry := &r.matched[index]
		if entry.node == at && entry.isObject == isObject && ((isObject && entry.key == key) || (!isObject && entry.primitive == value)) {
			return entry.mask
		}
	}
	mask := matchingMask(mutations, value, r.matcherFunc())
	if r.nMatched < matchedRoom {
		r.matched[r.nMatched] = matchedMask{node: at, held: object, key: key, isObject: isObject, primitive: value, mask: mask}
		r.nMatched++
	}
	return mask
}

// runs are kept for the next validation once one has answered and nothing can hold on to it.
var runs = sync.Pool{New: func() any { return new(run) }}

// release gives a run back once its issues have been taken out of it.
func (r *run) release() {
	*r = run{}
	runs.Put(r)
}

// matcherFunc gives the run's matcher, made on the first call, so a schema without conditions makes none.
func (r *run) matcherFunc() matcher {
	if r.match == nil {
		r.match = matcherOf(r.matching)
	}
	return r.match
}

// info is what a message function and a translator get, made when one is first asked for.
func (r *run) info() *MessageInfo {
	if r.sources.info == nil {
		r.sources.info = &MessageInfo{context: r.context}
	}
	return r.sources.info
}

// followed is a reference being followed, and how deep in the value it was.
type followed struct {
	key   string
	level int
}

// matcher answers a schema's conditions in its package evaluation, with input leaves reading the value at the node.
type matcher func(conditions any, input featurevisor.ConditionReader) bool

func (r *run) trialRun() *run {
	return &run{schema: r.schema, sources: r.sources, translate: r.translate, trial: true, depth: r.depth, following: r.following, match: r.matcherFunc(), reading: r.reading, around: r.around, scope: r.scope, facts: r.facts, trials: r.trials}
}

// position is where validation is in a value: its path, its message path and the schema messages around it.
type position struct {
	path []any
	lookup
}

// validator is a compiled schema node.
type validator func(value any, r *run, at position)

// typedValidator is a type's rules. rules is nil for the node itself, or a copy whose keywords hold what they read.
type typedValidator func(value any, r *run, at position, rules node)

func noValidator(any, *run, position) {}

// failure is why a schema fails values closed, reported once per datafile by the store as a diagnostic.
type failure struct {
	code   string
	schema string
	// pattern is the pattern that does not compile.
	pattern string
	// check and path name a check in code or an option source's lookup that threw or rejected.
	check string
	path  string
	// keyword and format name what a newer release reads, and read where a keyword's value comes from.
	keyword string
	format  string
	read    string
	// construct names a condition the SDK does not know, under keyword "conditions".
	construct string
	err       error
}

// resolver gives the schemas of the current datafile by key, compiled, and what compiling a node reads.
type resolver interface {
	resolve(key string) (node, validator, bool)
	// entry gives a schema's node without compiling it, for what reads a node: references, annotations and messages.
	entry(key string) node
	// compile gives a node's validator, compiled once for the node.
	compile(object any) validator
	// rules gives a node's rules with the mutations an id names applied, the same map for the same node and id.
	rules(object node, id string) (node, error)
	// use gives what a reference with overrides leads to, made once while it leads to the same schema.
	use(reference node, target node, build func() node) node
	// variants gives what a oneOf's branches came to, made again once a branch leads to another schema.
	variants(object node, valid func(*knownVariants) bool, build func() *knownVariants) *knownVariants
	// edition moves when any schema does, so what references led to stands while it stays.
	edition() uint64
	fail(failed failure)
	// unsupported gives the first construct in the conditions of a node's mutations and issues entries that the SDK does not know, or empty.
	unsupported(object node) string
	pattern(source string) *regexp.Regexp
}

// maxReferenceDepth is the most references a validation follows inside one another, which limits
// how deep a value can nest through them: a tree whose nodes each reference the tree's schema can be
// 128 levels deep. A loop of references at one value, which lint rejects, reaches the limit too. Past
// it, the walk fails closed.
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
		// A path can be shared with the walk that goes on, so what is kept is a copy.
		r.shapes = append(r.shapes, append([]any{}, at.path...))
	}
	if r.trial || r.scope.Err() != nil {
		return
	}
	if r.entries != nil {
		if code == CodeRefine {
			r.entries.add(at.path)
		}
		return
	}
	// The field's title, so a message can say {title} is required.
	title := at.title
	if title == "" {
		title = at.listTitle
	}
	// An open object's value's key, so a message can name which, never over a key of the issue's own.
	_, hasKey := params["key"]
	addKey := at.valueKey != "" && !hasKey
	if title != "" || addKey {
		withTitle := make(map[string]any, len(params)+2)
		for key, value := range params {
			withTitle[key] = value
		}
		if title != "" {
			withTitle["title"] = title
		}
		if addKey {
			withTitle["key"] = at.valueKey
		}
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
		if translated := r.translate(r.issues[index], r.info()); translated != "" {
			r.issues[index].Message = translated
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

// overridesKey is where a reference keeps what mutations of the nodes around it change for this use of
// the schema. A mutated node alone has it, never a datafile.
const overridesKey = "\x00overrides"

// referenceOf gives the schema a reference leads to, as this use of it has it: after the schema's own
// mutations come the changes that mutations around the reference make, so the use has the last word,
// and every other use stays as it is.
func referenceOf(reference node, resolve resolver) node {
	key, _ := reference["schema"].(string)
	target := resolve.entry(key)
	overrides, isList := asList(reference[overridesKey])
	if target == nil || !isList {
		return target
	}
	return resolve.use(reference, target, func() node {
		mutations := append(append([]any{}, listed(target["mutations"], nil)...), overrides...)
		return merged(target, map[string]any{"mutations": mutations})
	})
}

// besideReference is what sits beside a reference and belongs to the use, so a path to it stays there.
var besideReference = []any{"schema", "messages", "annotations", "excluded"}

// pastReference gives how much of an operation's path leads to a reference that the rest goes on
// past, and false when it does not.
func pastReference(rules any, path []any) ([]any, bool) {
	current := rules
	for index := 0; index < len(path); {
		part := path[index]
		if _, isReference := child(current, "schema").(string); isReference {
			beside := false
			for _, each := range besideReference {
				beside = beside || part == each
			}
			if !beside {
				return path[:index], true
			}
		}
		var next any
		if index+1 < len(path) {
			next = path[index+1]
		}
		switch part {
		case "properties":
			name, _ := next.(string)
			current = child(child(current, "properties"), name)
			index += 2
		case "items", "additionalProperties":
			current = child(current, part.(string))
			index++
		case "oneOf":
			branches, _ := asList(child(current, "oneOf"))
			current = nil
			if position, ok := number(next); ok && position >= 0 && position == math.Trunc(position) && int(position) < len(branches) {
				current = branches[int(position)]
			}
			index += 2
		default:
			return nil, false
		}
	}
	return nil, false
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
	referenced := annotationsOf(referenceOf(object, resolve), resolve, seen)
	if referenced != nil && own != nil {
		return merged(referenced, own)
	}
	if own != nil {
		return own
	}
	return referenced
}

func titleOf(value any, resolve resolver) string {
	return ownTitle(annotationsOf(value, resolve, nil))
}

// ownTitle gives the title annotations hold, which text that is empty or all white space is not.
func ownTitle(annotations map[string]any) string {
	title, _ := annotations["title"].(string)
	if trimmed(title) == "" {
		return ""
	}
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
		scopes = ownScopes(referenceOf(object, resolve), base, resolve, scopes, seen)
	}
	return scopes
}

// resolveNode gives what a node says without a value: the node a reference leads to, through any
// chain of references, and for one with variants its shared fields.
func resolveNode(value any, resolve resolver) node {
	return resolveNodeAt(value, resolve, nil)
}

// resolveNodeAt gives what a node says of a value: the node a reference leads to, and for one with
// variants, its shared fields with those of the variant the value says it is.
func resolveNodeAt(value any, resolve resolver, at any) node {
	resolved := followNode(value, resolve, nil)
	// A variant can have variants of its own, and a schema that is a variant of itself has them without end.
	for turns := 0; resolved != nil && turns < maxReferenceDepth; turns++ {
		variant := variantFor(resolved, at, resolve)
		if variant == nil {
			break
		}
		resolved = variant
	}
	return resolved
}

// followNode gives the node a reference leads to, through any chain of references, or nil for a loop.
func followNode(value any, resolve resolver, seen map[string]bool) node {
	for {
		object := asMap(value)
		if object == nil {
			return nil
		}
		key, isReference := asString(object["schema"])
		if !isReference {
			return object
		}
		// The set of references followed, made only for a node that is one.
		if seen == nil {
			seen = map[string]bool{}
		} else if seen[key] {
			return nil
		}
		seen[key] = true
		value = referenceOf(object, resolve)
	}
}

// branchKinds gives the kinds of value a branch takes, or nil when the branch alone cannot say.
func branchKinds(resolved node) map[string]bool {
	if resolved == nil {
		return nil
	}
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

// compileConstList compiles a oneOf of consts, which reports enum with its values, as an enum does.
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

// soleBranch gives the one branch of a oneOf that takes a value's kind, or nil when several do, none
// does, or a branch cannot say what it takes.
func soleBranch(object node, value any, resolve resolver) any {
	kind := kindOf(value)
	branches, _ := asList(object["oneOf"])
	var sole any
	for _, branch := range branches {
		kinds := branchKinds(resolveNode(branch, resolve))
		if kinds == nil {
			return nil
		}
		if !kinds[kind] {
			continue
		}
		if sole != nil {
			return nil
		}
		sole = branch
	}
	return sole
}

// oneOfKinds is the branch that takes each kind of value when no two take the same, and the edition it was worked out in.
type oneOfKinds struct {
	edition  uint64
	selected map[string]int
	disjoint bool
}

func compileOneOf(object node, resolve resolver) validator {
	branches, _ := asList(object["oneOf"])
	for _, branch := range branches {
		if _, leads := asMap(branch)["schema"]; leads {
			// Whether every branch is a const depends on the schemas the branches reference, which a
			// datafile can change without this node, so it is decided at each call.
			list, general := compileConstList(object, resolve), compileOneOfBranches(object, resolve)
			return func(value any, r *run, at position) {
				if isConstList(object, resolve) {
					list(value, r, at)
				} else {
					general(value, r, at)
				}
			}
		}
	}
	if isConstList(object, resolve) {
		return compileConstList(object, resolve)
	}
	return compileOneOfBranches(object, resolve)
}

func compileOneOfBranches(object node, resolve resolver) validator {
	branchNodes, _ := asList(object["oneOf"])
	branches := make([]validator, len(branchNodes))
	for index, branch := range branchNodes {
		branches[index] = resolve.compile(branch)
	}
	// The kinds each branch takes, kept until a schema changes, since a branch, or a field that tells a
	// branch's own branches apart, can reference one.
	var mu sync.Mutex
	var cached *oneOfKinds
	kindsNow := func() *oneOfKinds {
		edition := resolve.edition()
		mu.Lock()
		current := cached
		mu.Unlock()
		if current != nil && current.edition == edition {
			return current
		}
		nodes := make([]node, len(branchNodes))
		for index, branch := range branchNodes {
			nodes[index] = resolveNode(branch, resolve)
		}
		// Disjoint when every branch can say what it takes and no kind repeats across them.
		current = &oneOfKinds{edition: edition, selected: map[string]int{}, disjoint: true}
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
		// Objects told apart by a field: the one the value names judges it, with the shared fields.
		if variant := variantFor(object, value, resolve); variant != nil {
			// A variant can have variants of its own, and a schema that is a variant of itself has them without end.
			if r.depth >= maxReferenceDepth {
				resolve.fail(failure{code: "schema_reference_depth", schema: r.schema})
				report(r, at, CodeRefineError, map[string]any{})
				return
			}
			r.depth++
			resolve.compile(variant)(value, r, at)
			r.depth--
			return
		}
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
		var tookBranch, tookRead any
		for index, branch := range branches {
			tried := tryBranch(branchNodes[index], branch, value, r, at, resolve)
			if tried.failed {
				continue
			}
			matches++
			tookBranch, tookRead = branchNodes[index], tried.read
		}
		if matches != 1 {
			report(r, at, CodeOneOf, map[string]any{"matches": matches})
		} else if r.reading != nil {
			r.reading.took(object, value, tookBranch, tookRead)
		}
	}
}

// trialKey is what a branch's answer about a map or a list can depend on: the branch, the value, how
// deep it is, the reference depth, the references followed at this value, and what is beside the value
// where the branch can read it.
type trialKey struct {
	branch   uintptr
	value    objectKey
	isMap    bool
	around   objectKey
	level    int
	depth    int
	followed string
}

// trial is whether a branch of a oneOf took a value, and the value as the branch read it. It holds what
// its key names by address, so no address is given to another value while it is kept.
type trial struct {
	branch, value, around any
	failed                bool
	read                  any
}

// looksBeside reports whether a branch can read what is beside its value, as a limit looked up by a
// field there does.
func looksBeside(branch any, resolve resolver) bool {
	found := resolveNode(branch, resolve)
	if found == nil {
		return false
	}
	_, hasOneOf := found["oneOf"]
	return hasOneOf || hasMutations(found) || len(readKeywords(found)) > 0
}

// tryBranch says whether a branch takes a value. Branches that lead to the same schema again, as a
// filter's or a tree's do, try what is inside the value once for each branch around it, twice as often
// with every level, so a map or a list is tried once by each branch, and answers the same from then on.
func tryBranch(branch any, validate validator, value any, r *run, at position, resolve resolver) trial {
	found, nests := objectKeyOf(value)
	// An empty list holds nothing to try again, and every one has the same key.
	list, isList := value.([]any)
	nests = nests && (!isList || len(list) > 0)
	var key trialKey
	var around any
	if nests {
		// The items of a list see what is around the list, whatever the branch itself reads.
		if isList || looksBeside(branch, resolve) {
			around = r.around
		}
		beside, _ := objectKeyOf(around)
		level := len(at.path)
		// A reference followed at this very value is one the branch cannot come back to.
		followed := ""
		for index := len(r.following) - 1; index >= 0 && r.following[index].level == level; index-- {
			followed += strconv.Quote(r.following[index].key)
		}
		key = trialKey{branch: identity(asMap(branch)), value: found, isMap: !isList, around: beside, level: level, depth: r.depth, followed: followed}
		if kept, ok := r.trials[key]; ok {
			return kept
		}
		if r.trials == nil {
			r.trials = map[trialKey]trial{}
		}
	}
	// Each branch can exclude, trim or leave blank other fields than the next.
	read := value
	if r.reading != nil {
		read = r.reading.read(branch, value)
	}
	own := r.trialRun()
	validate(read, own, at)
	tried := trial{branch: branch, value: value, around: around, failed: own.failed, read: read}
	if nests {
		r.trials[key] = tried
	}
	return tried
}

// numberKeyword gives a keyword that holds a number, and false without one.
func numberKeyword(object node, key string) (float64, bool) {
	value, found := object[key]
	if !found {
		return 0, false
	}
	return number(value)
}

// ofRules gives what a type's rules take from a node, worked out once for the node itself, which is
// asked for with no rules, and again for a copy that holds what it read.
func ofRules[T any](object node, take func(rules node) T) func(rules node) T {
	own := take(object)
	return func(rules node) T {
		if rules == nil {
			return own
		}
		return take(rules)
	}
}

type optional struct {
	value float64
	set   bool
}

func optionalNumber(object node, key string) optional {
	value, set := numberKeyword(object, key)
	return optional{value, set}
}

func compileString(object node, resolve resolver) typedValidator {
	type lengths struct{ minLength, maxLength optional }
	limits := ofRules(object, func(rules node) lengths {
		return lengths{optionalNumber(rules, "minLength"), optionalNumber(rules, "maxLength")}
	})
	format, hasFormat := object["format"]
	source, hasPattern := asString(object["pattern"])
	var pattern *regexp.Regexp
	if hasPattern {
		pattern = resolve.pattern(source)
	}
	return func(value any, r *run, at position, rules node) {
		text := value.(string)
		limit := limits(rules)
		if hasFormat && !matchesFormat(format, text) {
			report(r, at, CodeFormat, map[string]any{"format": format})
		}
		// Code points lie between a quarter of the bytes and all of them, so they are counted only
		// when that does not already say the text is long enough and short enough.
		if bytes := len(text); (limit.minLength.set && float64((bytes+3)/4) < limit.minLength.value) ||
			(limit.maxLength.set && float64(bytes) > limit.maxLength.value) {
			length := codePointLength(text)
			if limit.minLength.set && float64(length) < limit.minLength.value {
				report(r, at, CodeMinLength, map[string]any{"minLength": limit.minLength.value, "length": length})
			}
			if limit.maxLength.set && float64(length) > limit.maxLength.value {
				report(r, at, CodeMaxLength, map[string]any{"maxLength": limit.maxLength.value, "length": length})
			}
		}
		if !hasPattern {
			return
		}
		// A pattern RE2 cannot compile fails closed, since no value can be shown to match it.
		if pattern == nil {
			resolve.fail(failure{code: "schema_pattern_unsupported", pattern: source})
		}
		// Text that is not valid UTF-8 matches no pattern.
		if pattern == nil || !utf8.ValidString(text) || !pattern.MatchString(text) {
			report(r, at, CodePattern, map[string]any{"pattern": source})
		}
	}
}

// numbers are the keywords a number's rules hold, each only when it is a number.
type numbers struct {
	minimum, maximum, exclusiveMinimum, exclusiveMaximum, multipleOf optional
}

func numbersOf(object node) numbers {
	return numbers{
		optionalNumber(object, "minimum"), optionalNumber(object, "maximum"),
		optionalNumber(object, "exclusiveMinimum"), optionalNumber(object, "exclusiveMaximum"),
		optionalNumber(object, "multipleOf"),
	}
}

func compileNumber(object node) typedValidator {
	limits := ofRules(object, numbersOf)
	return func(value any, r *run, at position, rules node) {
		bounds := limits(rules)
		n, _ := number(value)
		if bounds.minimum.set && n < bounds.minimum.value {
			report(r, at, CodeMinimum, map[string]any{"minimum": bounds.minimum.value, "value": n})
		}
		if bounds.maximum.set && n > bounds.maximum.value {
			report(r, at, CodeMaximum, map[string]any{"maximum": bounds.maximum.value, "value": n})
		}
		if bounds.exclusiveMinimum.set && n <= bounds.exclusiveMinimum.value {
			report(r, at, CodeExclusiveMinimum, map[string]any{"exclusiveMinimum": bounds.exclusiveMinimum.value, "value": n})
		}
		if bounds.exclusiveMaximum.set && n >= bounds.exclusiveMaximum.value {
			report(r, at, CodeExclusiveMaximum, map[string]any{"exclusiveMaximum": bounds.exclusiveMaximum.value, "value": n})
		}
		if bounds.multipleOf.set && math.Mod(n, bounds.multipleOf.value) != 0 {
			report(r, at, CodeMultipleOf, map[string]any{"multipleOf": bounds.multipleOf.value, "value": n})
		}
	}
}

// repeatedAt gives the index of the first item that repeats an earlier one, or -1, in one pass.
func repeatedAt(list []any) int {
	seen := make(map[string]struct{}, len(list))
	for index, item := range list {
		text := textOf(item)
		if _, repeated := seen[text]; repeated {
			return index
		}
		seen[text] = struct{}{}
	}
	return -1
}

func compileArray(object node, resolve resolver) typedValidator {
	type counts struct{ minItems, maxItems optional }
	limits := ofRules(object, func(rules node) counts {
		return counts{optionalNumber(rules, "minItems"), optionalNumber(rules, "maxItems")}
	})
	var items validator
	if itemsNode, found := object["items"]; found {
		items = resolve.compile(itemsNode)
	}
	unique := object["uniqueItems"] == true
	return func(value any, r *run, at position, rules node) {
		list := value.([]any)
		limit := limits(rules)
		if limit.minItems.set && float64(len(list)) < limit.minItems.value {
			report(r, at, CodeMinItems, map[string]any{"minItems": limit.minItems.value, "count": len(list)})
		}
		if limit.maxItems.set && float64(len(list)) > limit.maxItems.value {
			report(r, at, CodeMaxItems, map[string]any{"maxItems": limit.maxItems.value, "count": len(list)})
		}
		if unique {
			if repeated := repeatedAt(list); repeated != -1 {
				report(r, at, CodeUniqueItems, map[string]any{"index": repeated})
			}
		}
		mpath := pushStrings(at.mpath, "[]")
		// An item without a title of its own is about the list, so it takes the list's.
		listTitle := at.title
		if listTitle == "" {
			listTitle = at.listTitle
		}
		for index, item := range list {
			itemAt := position{path: pushPath(at.path, index), lookup: lookup{mpath: mpath, scopes: at.scopes, listTitle: listTitle}}
			if items != nil {
				items(item, r, itemAt)
			} else if _, isText := item.(string); !isText {
				// An array without items holds strings only.
				report(r, itemAt, CodeType, map[string]any{"type": "string", "received": kindOf(item)})
			}
		}
	}
}

// requiredKey is a key an object requires for a value, with the key that asks for it when it is not the list.
type requiredKey struct {
	key       string
	dependent string
	brought   bool
}

// requiredKeys gives the keys an object requires for a value, in order, each with the key that
// asks for it, or none for one required lists: those, then for each key of dependentRequired the
// value has, the ones it brings. Each comes once, and a key whose value is absent is not there.
func requiredKeys(object node, value any) []requiredKey {
	keys := []requiredKey{}
	listedKeys := map[string]bool{}
	if list, ok := asList(object["required"]); ok {
		for _, item := range list {
			if key, isText := item.(string); isText && !listedKeys[key] {
				listedKeys[key] = true
				keys = append(keys, requiredKey{key: key})
			}
		}
	}
	dependent := asMap(object["dependentRequired"])
	for _, trigger := range sortedKeys(dependent) {
		brings, isList := asList(dependent[trigger])
		if !isList || !has(value, trigger) {
			continue
		}
		for _, item := range brings {
			if key, isText := item.(string); isText && !listedKeys[key] {
				listedKeys[key] = true
				keys = append(keys, requiredKey{key: key, dependent: trigger, brought: true})
			}
		}
	}
	return keys
}

// missingParams gives the params of a missing key's issue, naming the key that asks for it when another does.
func missingParams(key string, dependentOn string, brought bool) map[string]any {
	if !brought {
		return map[string]any{"key": key}
	}
	return map[string]any{"key": key, "dependentOn": dependentOn}
}

func compileObject(object node, resolve resolver) validator {
	properties := asMap(object["properties"])
	// Each property's name is boxed once, since a path holds it as a value of any type.
	type property struct {
		validate validator
		name     any
		key      string
	}
	compiled := make(map[string]property, len(properties))
	for key, node := range properties {
		compiled[key] = property{resolve.compile(node), key, key}
	}
	// Without dependentRequired, what an object requires is the same for every value.
	var required []requiredKey
	fixed := asMap(object["dependentRequired"]) == nil
	if fixed {
		required = requiredKeys(object, nil)
	}
	additional, hasAdditional := object["additionalProperties"]
	openKeys := hasAdditional && additional == true
	var compiledAdditional validator
	if asMap(additional) != nil {
		compiledAdditional = resolve.compile(additional)
	}
	// Properties in key order, so a value whose keys are all properties walks them without sorting its own.
	sortedProperties := make([]property, 0, len(compiled))
	for _, key := range sortedKeys(properties) {
		sortedProperties = append(sortedProperties, compiled[key])
	}
	const seenRoom = 16
	scannable := len(sortedProperties) <= seenRoom
	return func(value any, r *run, at position) {
		values := value.(map[string]any)
		// One look at the object's own keys: which properties it holds, and whether it holds nothing else.
		var held [seenRoom]any
		var seen uint32
		everyKeyIsProperty := false
		if scannable && len(values) <= len(sortedProperties) {
			count := 0
			for index := range sortedProperties {
				if item, found := values[sortedProperties[index].key]; found {
					held[index] = item
					seen |= 1 << index
					count++
				}
			}
			everyKeyIsProperty = count == len(values)
		}
		// Each key the object requires must be there, whatever properties holds.
		needs := required
		if !fixed {
			needs = requiredKeys(object, values)
		}
		for _, need := range needs {
			if _, found := values[need.key]; found {
				continue
			}
			field := properties[need.key]
			// What does not apply is never asked for.
			if child(field, "excluded") == true {
				continue
			}
			report(r, missingField(appendPath(at.path, need.key), appendStrings(at.mpath, need.key), at.scopes, field, resolve), CodeRequired, missingParams(need.key, need.dependent, need.brought))
		}
		// Its fields read the object around them, and what is around this object is back once they are judged.
		outer := r.around
		r.around = values
		if everyKeyIsProperty {
			for index := range sortedProperties {
				if seen&(1<<index) != 0 {
					property := &sortedProperties[index]
					property.validate(held[index], r, position{path: pushPath(at.path, property.name), lookup: lookup{mpath: pushStrings(at.mpath, property.key), scopes: at.scopes}})
				}
			}
			r.around = outer
			return
		}
		// Keys in a stable order, since Go's maps have none.
		for _, key := range sortedKeys(values) {
			item := values[key]
			if property, found := compiled[key]; found {
				property.validate(item, r, position{path: pushPath(at.path, property.name), lookup: lookup{mpath: pushStrings(at.mpath, key), scopes: at.scopes}})
			} else if openKeys {
				continue
			} else if compiledAdditional != nil {
				compiledAdditional(item, r, position{path: pushPath(at.path, key), lookup: lookup{mpath: pushStrings(at.mpath, "*"), scopes: at.scopes, valueKey: key}})
			} else if properties != nil || hasAdditional {
				// Anything but true or a schema, false included, takes no key beyond properties.
				// An extra key has no field of its own, so the object that rejects it words its issue, without a title.
				report(r, untitled(at, key), CodeAdditionalProperties, map[string]any{"key": key})
			} else if !isPrimitive(item) {
				// Without properties or additionalProperties, an object is flat.
				report(r, untitled(at, key), CodeType, map[string]any{"type": "primitive", "received": kindOf(item)})
			}
		}
		r.around = outer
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
			// A walk only goes deeper into the value, so the same key at the same depth is the same value.
			level := len(at.path)
			loops := r.depth >= maxReferenceDepth
			for index := len(r.following) - 1; !loops && index >= 0; index-- {
				loops = r.following[index].key == reference && r.following[index].level == level
			}
			if loops {
				resolve.fail(failure{code: "schema_reference_depth", schema: r.schema})
				report(r, at, CodeRefineError, map[string]any{})
				return
			}
			target := referenceOf(object, resolve)
			if target == nil {
				report(r, at, CodeSchemaNotFound, map[string]any{"schema": reference})
				return
			}
			r.depth++
			r.following = append(r.following, followed{reference, level})
			defer func() {
				r.depth--
				r.following = r.following[:len(r.following)-1]
			}()
			resolve.compile(target)(value, r, at)
		}
	}
	if _, isList := asList(object["oneOf"]); isList {
		return compileOneOf(object, resolve)
	}
	ofType := compileTyped(object, resolve)
	own := compileOwn(object, resolve, ofType)
	// A listed date, timestamp or version must still be one, so its typed rules run after the value matches.
	var typed validator
	if _, hasFormat := object["format"]; hasFormat {
		typed = own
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
	listedValue := func(options []any, value any, r *run, at position) {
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
	if names := readKeywords(object); len(names) > 0 {
		return func(value any, r *run, at position) {
			found := resolveKeywords(object, names, r.scope.Read, r.around)
			if found.problem != nil {
				resolve.fail(failure{code: found.problem.code, schema: r.schema, keyword: found.problem.keyword, read: found.problem.read})
				report(r, at, CodeRefineError, map[string]any{})
				return
			}
			for _, skipped := range found.skipped {
				resolve.fail(failure{code: "schema_read_skipped", schema: r.schema, keyword: skipped.keyword, read: skipped.read})
			}
			if options, isList := asList(found.rules["enum"]); isList {
				listedValue(options, value, r, at)
			} else {
				ofType(value, r, at, found.rules)
			}
		}
	}
	if options, ok := asList(object["enum"]); ok {
		return func(value any, r *run, at position) { listedValue(options, value, r, at) }
	}
	return own
}

// compileOwn is the node's own rules for a value, which for a known type checks the kind once and then runs
// that type's keywords alone, and nothing at all for text, a number or a boolean that has none.
func compileOwn(object node, resolve resolver, ofType typedValidator) validator {
	declared := object["type"]
	kind, _ := asString(declared)
	mismatch := func(value any, r *run, at position) {
		report(r, at, CodeType, map[string]any{"type": declared, "received": kindOf(value)})
	}
	has := func(keywords ...string) bool {
		for _, keyword := range keywords {
			if _, found := object[keyword]; found {
				return true
			}
		}
		return false
	}
	switch kind {
	case "string":
		if !has("minLength", "maxLength", "format", "pattern") {
			return func(value any, r *run, at position) {
				if _, isText := value.(string); !isText {
					mismatch(value, r, at)
				}
			}
		}
		text := compileString(object, resolve)
		return func(value any, r *run, at position) {
			if _, isText := value.(string); !isText {
				mismatch(value, r, at)
				return
			}
			text(value, r, at, nil)
		}
	case "integer", "number":
		whole := kind == "integer"
		if !has("minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf") {
			return func(value any, r *run, at position) {
				if n, isNumber := number(value); !isNumber || math.IsInf(n, 0) || math.IsNaN(n) || (whole && math.Trunc(n) != n) {
					mismatch(value, r, at)
				}
			}
		}
		numeric := compileNumber(object)
		return func(value any, r *run, at position) {
			if n, isNumber := number(value); !isNumber || math.IsInf(n, 0) || math.IsNaN(n) || (whole && math.Trunc(n) != n) {
				mismatch(value, r, at)
				return
			}
			numeric(value, r, at, nil)
		}
	case "boolean":
		return func(value any, r *run, at position) {
			if _, isBoolean := value.(bool); !isBoolean {
				mismatch(value, r, at)
			}
		}
	}
	return func(value any, r *run, at position) { ofType(value, r, at, nil) }
}

// compileTyped compiles a node's rules by its type: the type itself, then the keywords that type takes.
func compileTyped(object node, resolve resolver) typedValidator {
	declared, hasType := object["type"]
	kind, _ := asString(declared)
	known := kind == "string" || kind == "integer" || kind == "number" || kind == "boolean" || kind == "array" || kind == "object"
	// A type it does not know, such as "null" or one that is not text, fails every value.
	// With a type, only its own keywords can apply, so only they are compiled.
	var text, numeric, list typedValidator
	var keyed validator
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
	return func(value any, r *run, at position, rules node) {
		if hasType && (!known || !typeMatches(kind, value)) {
			report(r, at, CodeType, map[string]any{"type": declared, "received": kindOf(value)})
			return
		}
		switch value.(type) {
		case string:
			if text != nil {
				text(value, r, at, rules)
			}
		case []any:
			if list != nil {
				list(value, r, at, rules)
			}
		case map[string]any:
			if keyed != nil {
				keyed(value, r, at)
			}
		default:
			if _, isNumber := number(value); isNumber && numeric != nil {
				numeric(value, r, at, rules)
			}
		}
	}
}

// readInput gives the value at a dot path inside a value, through its own keys, for input leaves and
// reads, and whether there is one.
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

// anyBranch stands for a branch of a oneOf in a rule's path, since a value says which one it is, and a path does not.
const anyBranch = -1

// branchWith gives the first branch of a node's oneOf written in place that passes a test.
func branchWith(object node, test func(branch any) bool) node {
	branches, _ := asList(object["oneOf"])
	for _, branch := range branches {
		if test(branch) {
			return asMap(branch)
		}
	}
	return nil
}

// ruleOf gives where the rule an issue reports sits in a node's rules, such as
// properties.taxId.pattern, and whether the walk reached it, which it does not through a reference.
func ruleOf(rules any, path []any, issue Issue, resolve resolver) ([]any, bool) {
	// A missing or an extra key is a rule of the object around it.
	parent := issue.Code == CodeRequired || issue.Code == CodeAdditionalProperties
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
			name := partText(s)
			branch := branchWith(object, func(each any) bool { _, found := asMap(child(each, "properties"))[name]; return found })
			if branch == nil {
				return at, false
			}
			at = append(at, "oneOf", anyBranch, "properties", s)
			current = asMap(branch["properties"])[name]
		}
	}
	// A reference's rules are the schema's it leads to, where a change to this use names itself.
	if object := asMap(current); object != nil {
		if _, isReference := object["schema"].(string); isReference {
			return at, false
		}
	}
	switch issue.Code {
	case CodeRequired:
		key, _ := issue.Params["key"].(string)
		trigger, hasTrigger := issue.Params["dependentOn"].(string)
		list := []any{"required"}
		if hasTrigger {
			list = []any{"dependentRequired", trigger}
		}
		asks := func(each any) bool {
			var keys any = each
			for _, part := range list {
				keys = child(keys, part.(string))
			}
			items, _ := asList(keys)
			for _, item := range items {
				if item == key {
					return true
				}
			}
			return false
		}
		object := asMap(current)
		if object == nil {
			object = node{}
		}
		// A variant can ask for its own fields.
		// Which variant it is, is always asked for while there are variants, so only a change to which
		// branches there are is about it, never one inside a branch.
		if found := variantsOf(object, resolve); found != nil && found.key == key {
			return append(at, "oneOf", anyBranch), false
		} else if !asks(object) && branchWith(object, asks) != nil {
			at = append(append(at, "oneOf", anyBranch), list...)
		} else {
			at = append(at, list...)
		}
	case CodeAdditionalProperties:
		at = append(at, "properties", path[len(path)-1])
	default:
		// A list of consts reports enum for itself, so its rule is its oneOf, branches and all.
		if object := asMap(current); issue.Code == CodeEnum && object != nil && isConstList(object, resolve) {
			at = append(at, "oneOf")
		} else {
			at = append(at, string(issue.Code))
		}
	}
	return at, true
}

// asksFor reports whether an operation that reaches what an object requires has to do with the key
// an issue is about: one that adds a key to the list, or takes one out, is about that key alone,
// while one that sets the list is about all of it.
func asksFor(operation node, rule []any, issue Issue) bool {
	// A change to which branches there are is about the field that tells them apart, whatever it does.
	if len(rule) > 0 && rule[len(rule)-1] == anyBranch {
		return true
	}
	if issue.Code != CodeRequired {
		return true
	}
	if own, isList := asList(operation["own"]); isList {
		wanted, found := issue.Params["dependentOn"]
		if !found || wanted == nil {
			wanted = issue.Params["key"]
		}
		for _, item := range own {
			if identical(item, wanted) {
				return true
			}
		}
		return false
	}
	path, _ := asList(operation["path"])
	key, _ := issue.Params["key"].(string)
	return len(path) < len(rule) || operation["op"] == "set" || operation["value"] == key
}

// reaches reports whether an operation's path reaches a rule, as a prefix of it or, when the rule was reached, beyond it.
func reaches(operation []any, rule []any, whole bool) bool {
	for index := 0; index < len(operation) && index < len(rule); index++ {
		part := operation[index]
		// A selector picks an item by its fields, as any item can.
		if _, isSelector := part.(map[string]any); isSelector {
			continue
		}
		if rule[index] == anyBranch {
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

// matchingMask gives which of a node's mutations, at most 64, match the value at it, one bit for each.
func matchingMask(mutations []any, value any, match matcher) uint64 {
	input := inputReader(value)
	var mask uint64
	for index, mutation := range mutations {
		if match(asMap(mutation)["conditions"], input) {
			mask |= 1 << uint(index)
		}
	}
	return mask
}

// idOfMask writes the mutations a mask says match as an id such as "0,2,".
func idOfMask(mask uint64) string {
	var id strings.Builder
	for index := 0; index < 64; index++ {
		if mask&(1<<uint(index)) != 0 {
			id.WriteString(strconv.Itoa(index))
			id.WriteByte(',')
		}
	}
	return id.String()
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

// applyOperations applies operations as the SDK does, without changing the rules.
func applyOperations(rules node, operations []any) (node, error) {
	data, err := json.Marshal(operations)
	if err != nil {
		return nil, err
	}
	var parsed []featurevisor.VariableMutationOperation
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	applied, err := featurevisor.ApplyVariableOperations(rules, parsed)
	if err != nil {
		return nil, err
	}
	result := asMap(applied)
	if result == nil {
		return nil, fmt.Errorf("mutations of a schema node must keep it an object")
	}
	return result, nil
}

// valueAt gives the value a path of keys and indexes leads to in a node's rules.
func valueAt(rules any, path []any) any {
	current := rules
	for _, part := range path {
		if list, isList := asList(current); isList {
			index, ok := number(part)
			if !ok || index < 0 || int(index) >= len(list) {
				return nil
			}
			current = list[int(index)]
		} else if key, isText := part.(string); isText {
			current = child(current, key)
		} else {
			return nil
		}
	}
	return current
}

// operationNames are the operations the SDK knows, whose paths must reach what they change.
var operationNames = map[string]bool{"set": true, "append": true, "appendUnique": true, "removeValue": true, "prepend": true, "before": true, "after": true, "remove": true}

// reachedBy gives what one part of an operation's path reaches in a node's rules, and false when it reaches nothing.
func reachedBy(current any, part any) (any, bool) {
	if list, isList := asList(current); isList {
		if index, isNumber := number(part); isNumber {
			if index >= 0 && index == math.Trunc(index) && int(index) < len(list) {
				return list[int(index)], true
			}
			return nil, false
		}
		selector := asMap(asMap(part)["select"])
		property, isText := selector["property"].(string)
		values, isList := asList(selector["values"])
		if selector == nil || !isText || !isList {
			return nil, false
		}
		// An item a selector picks, as the SDK picks it.
		for _, item := range list {
			if object := asMap(item); object != nil {
				if held, found := object[property]; found {
					for _, wanted := range values {
						if same(held, wanted) {
							return item, true
						}
					}
				}
			}
		}
		return nil, false
	}
	if key, isText := part.(string); isText {
		if object := asMap(current); object != nil {
			value, found := object[key]
			return value, found
		}
	}
	return nil, false
}

// operationReaches reports whether an operation's path reaches what it changes, as lint requires: every
// part must be there, but for a set that adds a key to an object, or an item at a list's end. The SDK
// applies variables' operations that reach nothing as if they did, and a schema's mutation that does is
// from a datafile lint never checked, which fails closed.
func operationReaches(rules any, op string, path []any) bool {
	current := rules
	for index, part := range path {
		next, found := reachedBy(current, part)
		if !found {
			if index != len(path)-1 || op != "set" {
				return false
			}
			if list, isList := asList(current); isList {
				position, isNumber := number(part)
				return isNumber && position == float64(len(list))
			}
			_, isText := part.(string)
			return asMap(current) != nil && isText
		}
		current = next
	}
	return true
}

// applyMutation applies one mutation's operations in order, as the SDK does, each against the rules the
// earlier ones left and each reaching what it changes. A change past a reference stays with the
// reference instead, since the schema it leads to belongs to every other use too, and can change on its own.
func applyMutation(rules node, mutation map[string]any) (node, error) {
	operations, _ := asList(mutation["operations"])
	for _, item := range operations {
		operation := asMap(item)
		path, hasPath := asList(operation["path"])
		name, _ := operation["op"].(string)
		applied := any(operation)
		owner, past := pastReference(rules, path)
		if !past && hasPath && operationNames[name] && !operationReaches(rules, name, path) {
			return nil, fmt.Errorf("mutation %v cannot apply %s at %s, which reaches nothing", mutation["key"], name, stringify(path))
		}
		if past {
			reference := asMap(valueAt(rules, owner))
			change := merged(operation, map[string]any{"path": path[len(owner):]})
			override := map[string]any{"key": mutation["key"], "conditions": "*", "operations": []any{change}}
			value := merged(reference, map[string]any{overridesKey: append(listed(reference[overridesKey], nil), override)})
			if len(owner) == 0 {
				rules = value
				continue
			}
			applied = map[string]any{"op": "set", "path": owner, "value": value}
		}
		next, err := applyOperations(rules, []any{applied})
		if err != nil {
			return nil, err
		}
		rules = next
	}
	return rules, nil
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
	for _, index := range matchedOf(id) {
		var err error
		if rules, err = applyMutation(rules, asMap(mutations[index])); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

type variant struct {
	validate validator
	rules    node
	matched  []int
	err      error
}

// maxCombinations is how many combinations of matching mutations a node keeps, since values choose them
// and their number doubles with each mutation. Another one starts again, and shares the validators of
// every field its mutations leave alone.
const maxCombinations = 256

// compileMutations compiles a node whose rules change under conditions: each value is validated
// against the node with every mutation whose conditions match applied, in order. Each combination of
// matches compiles once while the node keeps it. An issue whose rule a matching mutation set or
// changed names the last such mutation.
func compileMutations(object node, resolve resolver) validator {
	mutations, _ := asList(object["mutations"])
	var mu sync.Mutex
	variants := map[string]*variant{}
	// Up to 64 mutations, which match in a number a combination is found by, and its text is made only for one not seen.
	byMask := map[uint64]*variant{}
	small := len(mutations) <= 64
	return func(value any, r *run, at position) {
		var current *variant
		var mask uint64
		var id string
		if small {
			mask = r.maskFor(object, mutations, value)
			mu.Lock()
			current = byMask[mask]
			mu.Unlock()
			if current == nil {
				id = idOfMask(mask)
			}
		} else {
			id = matchingMutations(object, value, r.matcherFunc())
			mu.Lock()
			current = variants[id]
			mu.Unlock()
		}
		if current == nil {
			current = &variant{matched: matchedOf(id)}
			current.rules, current.err = resolve.rules(object, id)
			if current.err == nil {
				current.validate = compileNode(current.rules, resolve)
			}
			mu.Lock()
			if len(byMask) >= maxCombinations || len(variants) >= maxCombinations {
				clear(byMask)
				clear(variants)
			}
			if small {
				byMask[mask] = current
			} else {
				variants[id] = current
			}
			mu.Unlock()
		}
		if current.err != nil {
			// Operations the interpreter refuses fail closed: no value can be shown to meet rules nobody can read.
			resolve.fail(failure{code: "schema_mutation_error", schema: r.schema, err: current.err})
			report(r, at, CodeRefineError, map[string]any{})
			return
		}
		start := len(r.issues)
		current.validate(value, r, at)
		// Without a matching mutation, no issue names one.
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
				rule, whole = ruleOf(current.rules, issue.Path[min(len(at.path), len(issue.Path)):], issue, resolve)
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

// setsRule reports whether a mutation set or changed the rule an issue reports, or, for an issue
// entry, the node's issues.
func setsRule(mutation map[string]any, issue Issue, rule []any, whole bool) bool {
	operations, _ := asList(mutation["operations"])
	for _, item := range operations {
		operation := asMap(item)
		path, ok := asList(operation["path"])
		if !ok {
			continue
		}
		if issue.Code == CodeRefine {
			for _, part := range path {
				if part == "issues" {
					return true
				}
			}
		} else if reaches(path, rule, whole) && asksFor(operation, rule, issue) {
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

// conditionTree gives conditions as a tree, since datafiles can carry them as JSON text, as features' are.
func conditionTree(conditions any) any {
	text, isText := conditions.(string)
	// As the SDK reads it, white space may come first.
	if isText {
		text = strings.TrimLeftFunc(text, isSpace)
	}
	if !isText || text == "" || !strings.ContainsRune("{[\"", rune(text[0])) {
		return conditions
	}
	var parsed any
	if json.Unmarshal([]byte(text), &parsed) != nil {
		return nil
	}
	return parsed
}

// readsOutside reports whether conditions read anything but the value validated: a segment, an
// attribute, a variable or a feature.
func readsOutside(conditions any) bool {
	tree := conditionTree(conditions)
	if list, isList := asList(tree); isList {
		for _, item := range list {
			if readsOutside(item) {
				return true
			}
		}
		return false
	}
	object := asMap(tree)
	if object == nil {
		text, isText := tree.(string)
		return isText && text != "*"
	}
	grouped := false
	for _, group := range []string{"and", "or", "not"} {
		if value, found := object[group]; found {
			grouped = true
			if readsOutside(value) {
				return true
			}
		}
	}
	if grouped {
		return false
	}
	valueFrom := asMap(object["valueFrom"])
	return object["input"] == nil || (valueFrom != nil && valueFrom["input"] == nil)
}

// inputsOf calls back with the input paths conditions read, in input and valueFrom, through every group.
func inputsOf(conditions any, found func(path string)) {
	conditions = conditionTree(conditions)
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
	if input, isText := object["input"].(string); isText {
		found(input)
	}
	if from := asMap(object["valueFrom"]); from != nil {
		if input, isText := from["input"].(string); isText {
			found(input)
		}
	}
	for _, group := range []string{"and", "or", "not"} {
		inputsOf(object[group], found)
	}
}

// entryParams gives an entry's params for its message: each literal as written, and each read
// answered, an input from the value at the entry's node. One with no value is left out, so the message fills it with nothing.
func entryParams(params map[string]any, value any, read reader) map[string]any {
	resolved := map[string]any{}
	if read == nil {
		read = func(map[string]any) (any, bool) { return nil, false }
	}
	for _, name := range sortedKeys(params) {
		if name == "refine" || name == "title" {
			continue
		}
		param := params[name]
		if source := asMap(param); source != nil {
			if found, ok := readSource(source, read, value); ok {
				resolved[name] = found
			}
		} else {
			resolved[name] = param
		}
	}
	return resolved
}

// compileIssues compiles an object's issues: after its own rules, each entry whose conditions match
// reports its issue at its path, with that field's title and the messages around it. An entry waits
// while an issue of shape sits at or inside its path, or anywhere in the object for an entry without
// one, as a check in code does, or at or inside a field its conditions read.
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
		if r.entriesAbove > 0 && len(at.path) >= r.entriesAbove {
			return
		}
		found := make([][]any, 0, len(r.shapes)-before)
		for _, path := range r.shapes[before:] {
			found = append(found, path[len(at.path):])
		}
		input := inputReader(value)
		for index, item := range entries {
			entry := asMap(item)
			if entry == nil || waitsFor(found, waits[index]) || !r.matcherFunc()(entry["conditions"], input) {
				continue
			}
			// The entry's own path, read once with the fields it waits for.
			parts := waits[index][0]
			if r.reading != nil && r.reading.excludes(object, parts, value) {
				continue
			}
			scopes := append([]scope{}, at.scopes...)
			var field any = object
			var held any = value
			for depth, part := range parts {
				field = asMap(resolveNodeAt(field, resolve, held)["properties"])[part]
				held = child(held, part)
				scopes = ownScopes(field, len(at.mpath)+depth+1, resolve, scopes, nil)
			}
			// An entry about the node itself is titled, and names its key, as the node's rules are.
			named := lookup{title: at.title, listTitle: at.listTitle, valueKey: at.valueKey}
			if len(parts) > 0 {
				named = lookup{title: titleOf(field, resolve)}
			}
			path := append([]any{}, at.path...)
			for _, part := range parts {
				path = append(path, part)
			}
			own, _ := entry["message"].(string)
			// The entry's own params, read only now that it reports, never over refine or title.
			params := map[string]any{}
			if given := asMap(entry["params"]); given != nil {
				params = entryParams(given, value, r.scope.Read)
			}
			params["refine"] = entry["key"]
			named.mpath, named.scopes, named.own = appendStrings(at.mpath, parts...), scopes, own
			report(r, position{path: path, lookup: named}, CodeRefine, params)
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

// knownKeys are the keys a delivered node may hold in this release: the keywords this package reads,
// and what sits beside them. Datafiles carry no authoring keys, so any other key is a keyword from a
// newer release.
var knownKeys = []string{
	"type", "schema", "oneOf", "format", "enum", "const", "minimum", "maximum", "exclusiveMinimum",
	"exclusiveMaximum", "multipleOf", "minLength", "maxLength", "pattern", "items", "minItems",
	"maxItems", "uniqueItems", "properties", "required", "dependentRequired", "additionalProperties",
	"excluded", "blank", "trim", "messages", "annotations", "mutations", "issues", "hash", overridesKey,
}

// listKeywords hold a list, so anything else in one is from a newer release, such as a read.
var listKeywords = []string{"required", "oneOf", "mutations", "issues"}

// readingKeywords are the keywords that say how a field is read, with the values each can hold.
var readingKeywords = map[string][]any{
	"excluded": {true, false},
	"trim":     {true, false},
	"blank":    {"absent", "value"},
}

// unknownShape gives a keyword that holds a list, dependentRequired, whose fields each do, or one
// that says how a field is read, when it holds anything else.
func unknownShape(object node) (string, bool) {
	for _, keyword := range listKeywords {
		if value, found := object[keyword]; found {
			if _, isList := asList(value); !isList {
				return keyword, true
			}
		}
	}
	for _, keyword := range []string{"excluded", "trim", "blank"} {
		if value, found := object[keyword]; found {
			allowed := false
			for _, option := range readingKeywords[keyword] {
				allowed = allowed || option == value
			}
			if !allowed {
				return keyword, true
			}
		}
	}
	dependent, found := object["dependentRequired"]
	if !found {
		return "", false
	}
	fields := asMap(dependent)
	if fields == nil {
		return "dependentRequired", true
	}
	for _, key := range sortedKeys(fields) {
		if _, isList := asList(fields[key]); !isList {
			return "dependentRequired." + key, true
		}
	}
	return "", false
}

// unsupportedKeyword gives what a node holds that this release cannot read, a key or a format.
// Keys under annotations and messages are not keywords, so a newer annotation never fails a schema.
func unsupportedKeyword(object node) (failure, bool) {
	for _, key := range sortedKeys(object) {
		if !slices.Contains(knownKeys, key) && key != unchosenKey {
			return failure{code: "schema_keyword_unsupported", keyword: key}, true
		}
	}
	if shape, found := unknownShape(object); found {
		return failure{code: "schema_keyword_unsupported", keyword: shape}, true
	}
	if read, found := unsupportedRead(object); found {
		return failure{code: "schema_keyword_unsupported", keyword: read}, true
	}
	if format, found := object["format"]; found && !isFormatName(format) {
		return failure{code: "schema_keyword_unsupported", keyword: "format", format: fmt.Sprint(format)}, true
	}
	return failure{}, false
}

// compileNode compiles a schema node into a validator, with its messages and title in scope.
func compileNode(value any, resolve resolver) validator {
	// Any value of an open object that allows any is valid, whatever its type.
	if held := asMap(value); held != nil && len(held) == 0 && identity(held) == identity(anyValue) {
		return noValidator
	}
	validate := compileKnownNode(value, resolve)
	object := asMap(value)
	mutations, _ := asList(object["mutations"])
	entries, _ := asList(object["issues"])
	if len(mutations) == 0 && len(entries) == 0 {
		return validate
	}
	return func(input any, r *run, at position) {
		construct := resolve.unsupported(object)
		if construct == "" {
			validate(input, r, at)
			return
		}
		resolve.fail(failure{code: "schema_keyword_unsupported", schema: r.schema, keyword: "conditions", construct: construct})
		report(r, at, CodeRefineError, map[string]any{})
	}
}

func compileKnownNode(value any, resolve resolver) validator {
	object := asMap(value)
	if object == nil {
		return noValidator
	}
	// A keyword from a newer release fails the node closed, rather than letting
	// through what its rule would refuse.
	if unsupported, found := unsupportedKeyword(object); found {
		return func(_ any, r *run, at position) {
			failed := unsupported
			failed.schema = r.schema
			resolve.fail(failed)
			report(r, at, CodeRefineError, map[string]any{})
		}
	}
	if hasMutations(object) {
		return compileMutations(object, resolve)
	}
	rules := compileRules(object, resolve)
	if entries, _ := asList(object["issues"]); len(entries) > 0 {
		rules = compileIssues(object, rules, resolve)
	}
	messages := asMap(object["messages"])
	title := ownTitle(asMap(object["annotations"]))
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
