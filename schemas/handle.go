package schemas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// Handle is a schema's handle, or a field's. Everything it does reads the current datafile when it is used, so
// one handle stays right for the life of an application, and handles are safe to use from many goroutines. The
// maps and slices its members give are kept and shared by every caller, so read them and never change them.
type Handle struct {
	schemas *Schemas
	key     string
	steps   []step
	// pathText is the dotted path, made when first read.
	pathText     atomic.Pointer[string]
	options      *HandleOptions
	formMessages map[string]map[Code]Message
	view         *view

	// paths are those of the checks in options, read when first needed.
	pathsOnce sync.Once
	paths     []checkPath

	mu       sync.Mutex
	handles  map[string]*Handle
	compiled *compiledField
	derived  *derivedMembers
}

// view is a view's input and context, and the depth of the handle WithInput was called on, where the input sits.
type view struct {
	values  any
	context featurevisor.Context
	from    int

	mu sync.Mutex
	// shared is what every handle of the view shares, until the datafile or the context changes.
	shared *viewShared
}

type viewShared struct {
	entry uintptr
	// changes is the store's count when it was made.
	changes  uint64
	adjusted *adjusted
	// read is the values as the rules read them, once a handle has asked.
	read    any
	hasRead bool
	judged  *judged
}

type compiledField struct {
	// edition is the one the field was located in.
	edition  uint64
	validate validator
	location location
}

// derivedMembers are the members a handle derives from its node, kept until the datafile, or a
// view's context, changes: the node, in a view resolved, and what was made from it.
type derivedMembers struct {
	version any
	// changes is the store's count the members were made at.
	changes uint64
	// reads is whether the schema reads values, so what describes it follows the context.
	reads bool

	once      sync.Once
	described described
	mu        sync.Mutex
	made      map[string]any
}

// described is what a handle describes: its node, in a view resolved, and where its field stands.
type described struct {
	node     any
	required bool
	excluded bool
	// readOnly is whether an object it sits in is read only.
	readOnly bool
	// value is the field's value in a view, as the rules read it, or absent.
	value any
}

func newHandle(schemas *Schemas, key string, options *HandleOptions, steps []step, v *view) *Handle {
	h := &Handle{schemas: schemas, key: key, options: options, steps: steps, view: v}
	if options != nil {
		h.formMessages = formMessages(options.Messages)
	}
	return h
}

// maxFieldHandles is how many field handles a handle keeps for the paths asked of it, before it starts again.
const maxFieldHandles = 1024

// Key is the schema's key, such as "signUp".
func (h *Handle) Key() string { return h.key }

// Path is the field's path in its schema, such as "address.city" or "items[].name", or empty for the schema.
func (h *Handle) Path() string {
	if text := h.pathText.Load(); text != nil {
		return *text
	}
	text := formatSteps(h.steps)
	h.pathText.Store(&text)
	return text
}

// Name is its own key in the object it sits in, such as "city", or empty for the schema itself.
func (h *Handle) Name() string {
	if len(h.steps) == 0 {
		return ""
	}
	return h.steps[len(h.steps)-1].part()
}

func (h *Handle) store() *store { return h.schemas.store }

func contextOf(options []ValidateOptions) featurevisor.Context {
	if len(options) > 0 {
		return options[0].Context
	}
	return nil
}

// Validate validates a value: maps, slices and primitives as encoding/json
// decodes them, or anything encoding/json can encode, such as a request struct.
// Checks in code are waited for, without a deadline. The result's Value is the
// value as the rules read it: one they read as it is comes back as it was given,
// a request struct included, and one they change comes back as the maps and
// lists the package works with, since the value given never changes.
func (h *Handle) Validate(value any, options ...ValidateOptions) Result {
	result, _ := h.ValidateContext(context.Background(), value, options...)
	return result
}

// ValidateContext validates a value, giving ctx to every check in code, which
// run concurrently. It returns ctx's error when ctx ends before they answer.
func (h *Handle) ValidateContext(ctx context.Context, value any, options ...ValidateOptions) (Result, error) {
	input, shallow := plainValue(value)
	given := contextOf(options)
	if !shallow {
		// Too deep to walk, so it fails closed, worded as any issue is.
		r := h.run(access{context: h.contextFor(given), match: func(any, featurevisor.ConditionReader) bool { return false }})
		report(r, position{path: []any{}}, CodeRefineError, map[string]any{})
		translateIssues(r, 0)
		return Result{Value: value, Issues: r.issues}, nil
	}
	// A field validated alone, as form libraries' field validators do, is absent without a value.
	if value == nil && len(h.steps) > 0 {
		input = absent
	}
	// The rules run in the schema's evaluation, and checks in code after it.
	r, at, found, read := h.answered(given, input)
	if !found {
		issues := r.issues
		r.release()
		return Result{Value: value, Issues: issues}, nil
	}
	answer := h.given(value, input, read)
	checks := h.checks()
	if len(checks) == 0 {
		issues := r.issues
		r.release()
		if len(issues) == 0 {
			return Result{Value: answer}, nil
		}
		return Result{Value: value, Issues: issues}, nil
	}
	return h.runChecks(ctx, value, answer, given, r, at, checks)
}

// given gives what a value that passed answers with: the value as it was given where the rules read
// all of it as it is, and otherwise what they read.
func (h *Handle) given(value any, input any, read any) any {
	if read == absent {
		return nil
	}
	if identical(read, input) {
		return value
	}
	return read
}

// IsValid reports whether a value passes.
func (h *Handle) IsValid(value any, options ...ValidateOptions) bool {
	return h.Validate(value, options...).Valid()
}

// Parse returns the value as the rules read it, or a *Error with the issues found.
func (h *Handle) Parse(value any, options ...ValidateOptions) (any, error) {
	result := h.Validate(value, options...)
	if !result.Valid() {
		return nil, &Error{Schema: h.key, Issues: result.Issues}
	}
	return result.Value, nil
}

// contextFor gives the context a call evaluates with: a view's, with one given to the call merged over it.
func (h *Handle) contextFor(given featurevisor.Context) featurevisor.Context {
	if h.view == nil || h.view.context == nil {
		return given
	}
	merged := featurevisor.Context{}
	for key, item := range h.view.context {
		merged[key] = item
	}
	for key, item := range given {
		merged[key] = item
	}
	return merged
}

// run gives a run that reports with the handle's messages and the application's, and answers conditions with match.
func (h *Handle) run(given access) *run {
	r := new(run)
	h.setup(r, given)
	return r
}

// setup makes a run ready for a validation of the handle's schema.
func (h *Handle) setup(r *run, given access) {
	s := h.store()
	r.schema = h.key
	r.sources = sources{form: h.formMessages, app: h.schemas.options.Messages}
	r.translate = h.schemas.options.Translate
	r.match = given.match
	r.matching = given.scope
	r.scope = given.scope
	r.context = given.context
	r.facts = s.factsOf(h.key)
	r.ready = true
	// What answers no message to word, such as a plain rule that passes, needs no info.
	if r.translate != nil || len(r.sources.app) > 0 || len(r.sources.form) > 0 {
		r.sources.info = &MessageInfo{context: given.context}
	}
	if r.facts.input.get(func() bool { return readsInput(s.entry(h.key), s) }) {
		r.reading = newReading(adjusterIn(r, s), s)
	}
}

// evaluated runs the body with a run in a read of the schema, so modules see it
// and its conditions read the context they leave, for what answers nothing on
// its own, such as the issues a whole input has for checks in code.
func (h *Handle) evaluated(given featurevisor.Context, body func(r *run)) {
	h.store().read(h.key, h.contextFor(given), func(given access) {
		body(h.run(given))
	})
}

// answered validates a value against the schema's rules in the schema's
// evaluation, as an answer, so modules see the validation through every phase
// and observers count it, and answers from what comes back: valid drops the
// rules' issues, and an evaluation that failed, or invalid with no issue to
// show, fails the value closed with one refineError at the root, worded like
// every other issue, since no value can be shown to meet rules that could not be
// read. Once a condition failed the evaluation, nothing is worded for it. read
// is the value as the rules judged it, which is what a valid one answers with:
// a field that does not apply is never judged, so it is never handed on either.
func (h *Handle) answered(given featurevisor.Context, value any) (*run, located, bool, any) {
	s := h.store()
	context := h.contextFor(given)
	r := runs.Get().(*run)
	r.read = value
	// Read before the evaluation takes its context, for what is kept of a view's values.
	r.changes = s.changes()
	reason := s.evaluate(h.key, context, func(given access) featurevisor.PackageAnswer {
		root, rootFound := s.resolveRoot(h.key)
		h.setup(r, given)
		r.at, r.found = h.applyRules(value, r, root, rootFound)
		if r.found && r.reading != nil {
			r.read = r.reading.settled(r.at.node, r.at.value)
		}
		if given.scope.Err() != nil {
			// The answer is error whatever is answered.
			return featurevisor.PackageAnswer{}
		}
		return validationAnswer(r, root, rootFound)
	})
	if !r.ready {
		h.setup(r, access{context: context, match: func(any, featurevisor.ConditionReader) bool { return false }})
	}
	r.scope = featurevisor.PackageEvaluationScope{}
	if reason == ReasonValid {
		r.issues = nil
	} else if reason == featurevisor.EvaluationReasonError || len(r.issues) == 0 {
		r.issues = nil
		r.found = false
		report(r, position{path: []any{}}, CodeRefineError, map[string]any{})
		translateIssues(r, 0)
	}
	return r, r.at, r.found, r.read
}

// validationAnswer is what a validation of the schema's rules answers modules:
// its reason, and each issue by its path, its code and its mutation. A valid
// one shares the answer compiled with the schema.
func validationAnswer(r *run, root compiledNode, rootFound bool) featurevisor.PackageAnswer {
	if !r.failed && root.valid != nil {
		return featurevisor.PackageAnswer{Reason: ReasonValid, Details: root.valid}
	}
	hash, _ := root.node["hash"].(string)
	if !r.failed {
		return featurevisor.PackageAnswer{Reason: ReasonValid, Details: EvaluationDetails{Valid: true, Hash: hash, Issues: noIssues}}
	}
	issues := make([]EvaluationIssue, len(r.issues))
	for index, issue := range r.issues {
		issues[index] = EvaluationIssue{Path: issue.Path, Code: issue.Code, Mutation: issue.Mutation}
		// An entry's key tells apart entries that report at one path. It is authored text, never a value.
		if refine, isText := issue.Params["refine"].(string); isText && issue.Code == CodeRefine {
			issues[index].Refine = refine
		}
	}
	reason := ReasonInvalid
	if !rootFound {
		reason = ReasonSchemaNotFound
	}
	return featurevisor.PackageAnswer{Reason: reason, Details: EvaluationDetails{Valid: false, Hash: hash, Issues: issues}}
}

// located is where a field sits, and how its value is read there.
type located struct {
	validate validator
	node     any
	lookup
	required    bool
	dependentOn string
	around      any
	// excluded is whether the field, or one it sits in, is excluded, so nothing about it is judged.
	excluded bool
	// value is the value as the rules read it, or absent.
	value any
	// input is the whole input as the rules read it, in a view from the schema's root, or the value.
	input any
	// whole is, for a field of a view, the view's whole input, whose objects' entries about the field it runs.
	whole *whole
}

// whole is a view's whole input, with a field's value in its place, and where the field sits in it.
type whole struct {
	validate validator
	value    any
	at       position
	// inside is the field's path from the view's root.
	inside []any
	// judged is what is kept of the view's values, where the field's value is the one the view holds.
	view   *view
	judged *judged
}

// plainWalk is how a handle outside a view walks: with the mutations that always apply, for a schema that has any.
func (h *Handle) plainWalk(match matcher) *walk {
	s := h.store()
	// The mutations whose conditions read no input are answered in the schema's evaluation, with the instance's context.
	if match != nil && s.contextMutates(h.key) {
		return &walk{value: absent, from: 0, adjust: s.adjuster(contextOnly(match)), open: true}
	}
	if s.alwaysChanges(h.key) {
		return &walk{value: absent, from: 0, adjust: h.store().adjuster(alwaysMatch), open: true}
	}
	return nil
}

// readView gives a view's values as the rules read them, from the handle WithInput was called on.
func (h *Handle) readView(v *view, root any, values any, reading *reading) any {
	if reading == nil {
		return values
	}
	if v.from == 0 {
		return reading.read(root, values)
	}
	if start, found := locate(h.store(), root, h.steps[:v.from], lookup{}, nil); found {
		return reading.read(start.node, values)
	}
	return values
}

// readAlone gives a value read outside a view: as a field, which can be absent, or as a schema's own value or a list's item.
func readAlone(object any, value any, steps []step, reading *reading) any {
	if len(steps) == 0 || steps[len(steps)-1].kind == stepIndex || steps[len(steps)-1].kind == stepItems {
		return reading.read(object, value)
	}
	if value == absent {
		return absent
	}
	return fieldOf(reading.read(node{"properties": node{"field": object}}, map[string]any{"field": value}), "field")
}

// locateField says where this handle's field sits in its schema, or false when the datafile lacks it. In a view,
// the fields around it read the view's values, with the value being validated in the field's place.
func (h *Handle) locateField(value any, r *run, resolved compiledNode, found bool) (located, bool) {
	s := h.store()
	if !found {
		return located{}, false
	}
	root := resolved.node
	if h.view == nil {
		// A field's node is kept until its schema changes.
		field, ok := h.plainLocation(resolved, r.facts, r)
		if !ok {
			return located{}, false
		}
		read := value
		if r.reading != nil {
			read = readAlone(field.node, value, h.steps, r.reading)
		}
		return located{validate: field.validate, node: field.node, lookup: lookup{mpath: field.mpath, scopes: field.scopes, listTitle: h.itemListTitle(root, r, nil), valueKey: openKeyOf(h.steps, field.mpath)}, required: field.required,
			dependentOn: field.dependentOn, around: field.around, excluded: field.excluded, value: read, input: read}, true
	}
	inside := h.steps[h.view.from:]
	placedValues, placed := place(h.view.values, inside, value)
	holdsEntries := placed && s.holdsEntries(h.key)
	// Reading the input and judging its entries cost as much as the whole form, so the fields that
	// hold the view's values share them. A field's own map or list is handed on to the caller, which
	// can change it, so it is read for itself.
	var kept *judged
	var values any
	if _, object := objectKeyOf(value); !object && placed && (r.reading != nil || holdsEntries) && identical(placedValues, h.view.values) {
		kept = h.judgedOf(h.view, r, root)
		values = kept.values
	} else {
		values = h.readView(h.view, root, placedValues, r.reading)
	}
	field, ok := locate(s, root, h.steps, lookup{}, &walk{value: values, from: h.view.from, adjust: adjusterIn(r, s)})
	if !ok {
		return located{}, false
	}
	// A path that names one place in a view has been read there. Any other is read alone.
	placedAt := placed
	for _, each := range inside {
		placedAt = placedAt && (each.kind == stepKey || each.kind == stepIndex)
	}
	read := value
	if r.reading != nil {
		if placedAt {
			read = field.value
		} else {
			read = readAlone(field.node, value, h.steps, r.reading)
		}
	}
	input := read
	if h.inRootView() {
		input = values
	}
	// The entries of the objects around a field judge the view's whole input, as validating it would.
	var around *whole
	if holdsEntries && placedAt && len(inside) > 0 {
		var start location
		ok := true
		if h.view.from == 0 {
			start = location{node: root}
		} else {
			start, ok = locate(s, root, h.steps[:h.view.from], lookup{}, nil)
		}
		if ok {
			path := make([]any, len(inside))
			for index, each := range inside {
				if each.kind == stepIndex {
					path[index] = each.index
				} else {
					path[index] = each.key
				}
			}
			around = &whole{validate: s.compile(start.node), value: values, at: position{path: []any{}, lookup: lookup{mpath: start.mpath, scopes: start.scopes}}, inside: path, view: h.view, judged: kept}
		}
	}
	// An optional object the input does not hold, or that holds no values once read, asks for none of
	// its fields, as validating the whole input does not.
	required := field.required && !(placedAt && len(inside) > 1 && field.around == absent)
	listTitle := h.itemListTitle(root, r, &walk{value: values, from: h.view.from, adjust: adjusterIn(r, s)})
	return located{validate: s.compile(field.node), node: field.node, lookup: lookup{mpath: field.mpath, scopes: field.scopes, listTitle: listTitle, valueKey: openKeyOf(h.steps, field.mpath)}, required: required,
		dependentOn: field.dependentOn, around: field.around, excluded: field.excluded, value: read, input: input, whole: around}, true
}

// listTitleOf gives the title of the nearest list a field's path is an item of, the one an item without
// a title of its own takes, or empty.
func listTitleOf(s *store, root any, steps []step, w *walk) string {
	// Looking through every list around a place costs the square of its path, which a request chooses.
	if len(steps) > maxPathSteps {
		return ""
	}
	for end := len(steps) - 1; end >= 0; end-- {
		if steps[end].kind != stepIndex && steps[end].kind != stepItems {
			break
		}
		if list, ok := locate(s, root, steps[:end], lookup{}, w); ok {
			if title := titleOf(list.node, s); title != "" {
				return title
			}
		}
	}
	return ""
}

// openKeyOf is the key of the open object's value that steps lead to, which its issues carry, or empty.
func openKeyOf(steps []step, mpath []string) string {
	if len(steps) == 0 || len(mpath) == 0 || mpath[len(mpath)-1] != "*" {
		return ""
	}
	if last := steps[len(steps)-1]; last.kind == stepKey {
		return last.key
	}
	return ""
}

// readsAsNothing reports whether a saved value is an object that holds no value, as an untouched group
// does: empty, or with every value blank as reading reads it. An excluded field's value is a value, since
// it starts with it for when it applies.
func (h *Handle) readsAsNothing(saved any) bool {
	object, isObject := saved.(map[string]any)
	if !isObject {
		return false
	}
	if len(object) == 0 {
		return true
	}
	s := h.store()
	if !s.readsInput(h.key) {
		return false
	}
	described, _ := h.derive("node", true, func(d described, _ resolver) any { return d.node }).(map[string]any)
	if described == nil {
		return false
	}
	reading := newReading(func(value any, _ any) any { return value }, s)
	reading.keepExcluded = true
	read, isMap := reading.read(described, saved).(map[string]any)
	return isMap && len(read) == 0
}

// itemListTitle is listTitleOf for this handle's own path, worked out only for an item.
func (h *Handle) itemListTitle(root any, r *run, w *walk) string {
	if len(h.steps) == 0 || (h.steps[len(h.steps)-1].kind != stepIndex && h.steps[len(h.steps)-1].kind != stepItems) {
		return ""
	}
	if w == nil {
		w = h.plainWalk(r.matcherFunc())
	}
	return listTitleOf(h.store(), root, h.steps, w)
}

// plainLocation gives where this handle's field sits outside a view, kept until a schema changes.
func (h *Handle) plainLocation(resolved compiledNode, facts *schemaFacts, r *run) (plainField, bool) {
	s := h.store()
	if len(h.steps) == 0 && !facts.always.get(func() bool { return alwaysChanges(s.entry(h.key), s) }) {
		return plainField{validate: resolved.validate, node: resolved.node}, true
	}
	// Mutations that read the context alone follow it, so what they say is not kept.
	if s.contextMutates(h.key) {
		field, ok := locate(s, resolved.node, h.steps, lookup{}, h.plainWalk(r.matcherFunc()))
		if !ok {
			return plainField{}, false
		}
		return plainFieldOf(field, s.compile(field.node)), true
	}
	h.mu.Lock()
	cached := h.compiled
	h.mu.Unlock()
	edition := s.edition()
	if cached != nil && cached.edition == edition {
		return plainFieldOf(cached.location, cached.validate), true
	}
	field, ok := locate(s, resolved.node, h.steps, lookup{}, h.plainWalk(nil))
	if !ok {
		return plainField{}, false
	}
	compiled := &compiledField{edition: edition, validate: s.compile(field.node), location: field}
	h.mu.Lock()
	h.compiled = compiled
	h.mu.Unlock()
	return plainFieldOf(field, compiled.validate), true
}

// plainField is where a field sits outside a view.
type plainField struct {
	validate    validator
	node        any
	mpath       []string
	scopes      []scope
	required    bool
	dependentOn string
	around      any
	excluded    bool
}

func plainFieldOf(field location, validate validator) plainField {
	return plainField{validate: validate, node: field.node, mpath: field.mpath, scopes: field.scopes, required: field.required,
		dependentOn: field.dependentOn, around: field.around, excluded: field.excluded}
}

// aroundRun is a run that judges a whole input again beside a field's own, keeping no issue of it.
func aroundRun(r *run) *run {
	return &run{schema: r.schema, sources: r.sources, translate: r.translate, match: r.matcherFunc(), matching: r.matching,
		reading: r.reading, scope: r.scope, context: r.context, facts: r.facts}
}

// entriesAround reports the issues a field's own node cannot: those the entries of the objects around it
// report about the field, or a field inside it, judged on the view's whole input. Their paths start at the field.
func entriesAround(w *whole, r *run) {
	// Every field of a form asks for the same input, so where its entries report is found once, and
	// only the fields they report about word them.
	if w.judged != nil && !w.judged.entriesOf(w.view, w, r).reaches(w.inside) {
		return
	}
	around := aroundRun(r)
	around.entriesAbove = len(w.inside)
	w.validate(w.value, around, w.at)
	for _, issue := range around.issues {
		if issue.Code != CodeRefine || !isAtOrInside(issue.Path, w.inside) {
			continue
		}
		issue.Path = append([]any{}, issue.Path[len(w.inside):]...)
		r.issues = append(r.issues, issue)
		r.failed = true
	}
}

func (h *Handle) applyRules(value any, r *run, root compiledNode, rootFound bool) (located, bool) {
	found, ok := h.locateField(value, r, root, rootFound)
	if !ok {
		// A field the schema lacks is not a schema the datafile lacks.
		if !rootFound {
			h.store().reportMissing(h.key)
		}
		params := map[string]any{"schema": h.key}
		if len(h.steps) > 0 {
			params["field"] = h.Path()
		}
		report(r, position{path: []any{}}, CodeSchemaNotFound, params)
	} else if found.excluded {
		// Whatever it holds, what does not apply is not judged.
	} else if found.value == absent && len(h.steps) > 0 {
		// A field validated alone, as form libraries' field validators do, is absent, and fails only if required.
		if found.required {
			// A key an open object requires is worded by its own key, as validating the whole value
			// words it, while its value's rules are worded by "*".
			last := h.steps[len(h.steps)-1]
			mpath := found.lookup.mpath
			if last.kind == stepKey && len(mpath) > 0 && mpath[len(mpath)-1] == "*" {
				report(r, missingField([]any{}, append(append([]string{}, mpath[:len(mpath)-1]...), last.key), found.lookup.scopes, nil, h.store()), CodeRequired, missingParams(h.Name(), found.dependentOn, found.dependentOn != ""))
			} else {
				report(r, missingField([]any{}, mpath, found.lookup.scopes, found.node, h.store()), CodeRequired, missingParams(h.Name(), found.dependentOn, found.dependentOn != ""))
			}
		}
	} else {
		r.around = found.around
		// Paths grow into room made once, so a field's costs no more than a place in it.
		rooted := found.lookup
		if len(found.lookup.mpath) <= pathRoom {
			rooted.mpath = append(r.mpathBuf[:0], found.lookup.mpath...)
		} else {
			rooted.mpath = append(make([]string, 0, len(found.lookup.mpath)+pathRoom), found.lookup.mpath...)
		}
		found.validate(found.value, r, position{path: r.pathBuf[:0], lookup: rooted})
	}
	if ok && !found.excluded && found.whole != nil {
		entriesAround(found.whole, r)
	}
	// Last, once mutations have named their issues.
	translateIssues(r, 0)
	return found, ok
}

// pathRoom is the depth a validation's paths have room for before they grow.
const pathRoom = 8

// valuesOf gives a view's values as its rules read them, read once for all its handles.
func (h *Handle) valuesOf(v *view, root any, adjust adjustFunc, changes uint64) any {
	s := h.store()
	if !s.readsInput(h.key) {
		return v.values
	}
	shared := h.sharedOf(v, changes)
	v.mu.Lock()
	read, hasRead := shared.read, shared.hasRead
	v.mu.Unlock()
	if hasRead {
		return read
	}
	// Read outside the lock, since conditions run the application's modules.
	read = h.readView(v, root, v.values, newReading(adjust, s))
	v.mu.Lock()
	defer v.mu.Unlock()
	if !shared.hasRead {
		shared.read, shared.hasRead = read, true
	}
	return shared.read
}

// sharedOf gives what a view's handles share, made again once the datafile or the context has
// changed. changes is the store's count, read before what is to be kept was worked out.
func (h *Handle) sharedOf(v *view, changes uint64) *viewShared {
	entry := identity(h.store().entry(h.key))
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.shared == nil || v.shared.entry != entry || v.shared.changes != changes {
		v.shared = &viewShared{entry: entry, changes: changes, adjusted: &adjusted{}}
	}
	return v.shared
}

// judged is what validating the fields of a view needs of its own values, worked out once while each
// field is validated with the value the view holds for it, as a form's are, and kept for the context
// the rules were answered with.
type judged struct {
	// root is the schema's node the values were read under, and held keeps its address its own.
	root    uintptr
	held    any
	context featurevisor.Context
	// values are the view's values as validating reads them.
	values any
	// entries are where the issue entries report in them, once a field has asked.
	entries *pathTree
}

// judgedOf gives what a view keeps of its own values for validating, made again when a module gives
// another context. Nothing is kept of an evaluation a condition failed.
func (h *Handle) judgedOf(v *view, r *run, root any) *judged {
	shared := h.sharedOf(v, r.changes)
	object := identity(asMap(root))
	v.mu.Lock()
	kept := shared.judged
	v.mu.Unlock()
	if kept != nil && kept.root == object && sameContext(kept.context, r.context) {
		return kept
	}
	// Read outside the lock, since conditions run the application's modules.
	made := &judged{root: object, held: root, context: r.context, values: h.readView(v, root, v.values, r.reading)}
	if r.scope.Err() == nil {
		v.mu.Lock()
		shared.judged = made
		v.mu.Unlock()
	}
	return made
}

// entriesOf gives where the issue entries report in a view's values, found once for all its fields.
func (j *judged) entriesOf(v *view, w *whole, r *run) *pathTree {
	v.mu.Lock()
	found := j.entries
	v.mu.Unlock()
	if found != nil {
		return found
	}
	entries := &pathTree{}
	own := aroundRun(r)
	own.entries = entries
	w.validate(w.value, own, w.at)
	if r.scope.Err() == nil {
		v.mu.Lock()
		j.entries = entries
		v.mu.Unlock()
	}
	return entries
}

// sameContext reports whether two contexts hold the same values, a map or a list by identity.
func sameContext(one featurevisor.Context, other featurevisor.Context) bool {
	if len(one) != len(other) {
		return false
	}
	for key, value := range one {
		found, ok := other[key]
		if !ok || !sameHeld(value, found) {
			return false
		}
	}
	return true
}

// sameHeld is identical, which also knows a list or a map of an application's own type.
func sameHeld(first any, second any) bool {
	if identical(first, second) {
		return true
	}
	a, b := reflect.ValueOf(first), reflect.ValueOf(second)
	if !a.IsValid() || !b.IsValid() || a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Slice:
		return a.Pointer() == b.Pointer() && a.Len() == b.Len()
	case reflect.Map:
		return a.Pointer() == b.Pointer()
	}
	return false
}

// describe gives the node this handle describes, in a view with the matching mutations applied at
// every depth, and whether the object it sits in requires it.
func (h *Handle) describe(reads bool) (described, bool) {
	s := h.store()
	root, _, found := s.resolve(h.key)
	if !found {
		return described{}, false
	}
	v := h.view
	if v == nil {
		describeIn := func(given *access) (described, bool) {
			var match matcher
			if given != nil {
				match = given.matcher()
			}
			walk := h.plainWalk(match)
			field, ok := locate(s, root, h.steps, lookup{}, walk)
			if !ok {
				return described{}, false
			}
			if !reads && walk == nil {
				return described{node: field.node, required: field.required, excluded: field.excluded, readOnly: field.readOnly, value: absent}, true
			}
			adjust := adjustFunc(func(value any, _ any) any { return value })
			if walk != nil {
				adjust = walk.adjust
			}
			var read reader
			if reads && given != nil {
				read = given.scope.Read
			}
			return described{node: resolveTree(field.node, absent, adjust, s, read, nil, true, nil, 0), required: field.required, excluded: field.excluded, readOnly: field.readOnly, value: absent}, true
		}
		// What its keywords read, and the mutations that read the context alone, follow the context
		// around it, with no condition that reads the input matched.
		if !reads && !s.contextMutates(h.key) {
			return describeIn(nil)
		}
		var result described
		var ok bool
		s.read(h.key, nil, func(given access) { result, ok = describeIn(&given) })
		return result, ok
	}
	// A view's mutations match in the schema's evaluation, with the view's context.
	var result described
	var ok bool
	changes := s.changes()
	s.read(h.key, v.context, func(given access) {
		adjust := adjustOnce(s.adjuster(given.matcher()), h.sharedOf(v, changes).adjusted)
		field, found := locate(s, root, h.steps, lookup{}, &walk{value: h.valuesOf(v, root, adjust, changes), from: v.from, adjust: adjust})
		if !found {
			return
		}
		var read reader
		if reads {
			read = given.scope.Read
		}
		result = described{node: resolveTree(field.node, field.value, adjust, s, read, field.around, field.open, nil, 0), required: field.required, excluded: field.excluded, readOnly: field.readOnly, value: field.value}
		ok = true
	})
	return result, ok
}

// members gives what this handle has derived from its node, made again once the datafile changes,
// since a field's can come from a referenced schema, and once the context or sticky values do, since
// conditions and keywords read them.
func (h *Handle) members() *derivedMembers {
	s := h.store()
	changes := s.changes()
	version := s.version(h.key)
	if version == nil {
		return nil
	}
	reads := s.readsValues(h.key)
	h.mu.Lock()
	defer h.mu.Unlock()
	current := h.derived
	if current == nil || current.version != version || current.changes != changes {
		current = &derivedMembers{version: version, changes: changes, reads: reads}
		h.derived = current
	}
	return current
}

// derive gives what a member derives from the node, kept until the datafile changes. It gives nil for a schema the datafile lacks.
func (h *Handle) derive(kind string, needsNode bool, make func(d described, resolve resolver) any) any {
	current := h.members()
	if current == nil {
		return nil
	}
	s := h.store()
	if needsNode {
		current.once.Do(func() {
			var found bool
			current.described, found = h.describe(current.reads)
			if !found {
				current.described = described{value: absent}
			}
		})
	}
	current.mu.Lock()
	made, found := current.made[kind]
	current.mu.Unlock()
	if found {
		return made
	}
	// What describes the node is only read once it has been made, which a member that needs none does not wait for.
	var d described
	if needsNode {
		d = current.described
	}
	made = make(d, s)
	current.mu.Lock()
	if current.made == nil {
		current.made = map[string]any{}
	}
	current.made[kind] = made
	current.mu.Unlock()
	return made
}

// written gives the node as the datafile holds it, whose every mutation and issue says what its rules read.
func (h *Handle) written() any {
	s := h.store()
	root, _, found := s.resolve(h.key)
	if !found {
		return nil
	}
	if field, ok := locate(s, root, h.steps, lookup{}, nil); ok {
		return field.node
	}
	return nil
}

type checkKind int

const (
	checkRefine checkKind = iota
	checkLookup
)

// check is a check in code, with its path read once, relative to the handle that runs it.
type check struct {
	key        string
	path       string
	message    string
	kind       checkKind
	steps      []step
	reads      [][]step
	refinement *Refinement
	source     *OptionSource
}

// reachesStep reports whether a source's step reaches a handle's: [] every index, * every key.
func reachesStep(s step, own step) bool {
	switch s.kind {
	case stepItems:
		return own.kind == stepItems || own.kind == stepIndex
	case stepValues:
		return own.kind == stepValues || own.kind == stepKey
	case stepKey:
		return own.kind == stepKey && own.key == s.key
	}
	return own.kind == stepIndex && own.index == s.index
}

// inRootView reports whether this is a field's handle in a view taken at the schema's root, whose values are the whole input.
func (h *Handle) inRootView() bool {
	return len(h.steps) > 0 && h.view != nil && h.view.from == 0
}

func parseReads(reads []string) [][]step {
	parsed := make([][]step, len(reads))
	for index, read := range reads {
		parsed[index] = parsePath(read)
	}
	return parsed
}

// checks gives the checks in code this handle runs, its sources' lookups first, then its refinements, its own or a field's share.
func (h *Handle) checks() []check {
	if h.options == nil {
		return nil
	}
	checks := []check{}
	add := func(c check, path string) {
		ownerSteps := parsePath(path)
		if len(h.steps) == 0 {
			c.steps = ownerSteps
			checks = append(checks, c)
			return
		}
		// A field's handle carries the checks at or inside it. One that reads other
		// fields needs the whole input, which only a view from the schema's root holds,
		// unless it reads only inside the field, where the issues it is matched against are.
		whole := h.inRootView()
		if len(ownerSteps) < len(h.steps) {
			return
		}
		if !whole {
			for _, read := range c.reads {
				if !startsWith(read, h.steps) {
					return
				}
			}
		}
		for index, own := range h.steps {
			if !reachesStep(ownerSteps[index], own) {
				return
			}
		}
		c.steps = ownerSteps[len(h.steps):]
		if !whole && len(c.reads) > 0 {
			relative := make([][]step, len(c.reads))
			for index, read := range c.reads {
				relative[index] = read[len(h.steps):]
			}
			c.reads = relative
		}
		checks = append(checks, c)
	}
	for index := range h.options.OptionSources {
		source := &h.options.OptionSources[index]
		if source.Lookup != nil {
			add(check{key: source.Key, path: source.Path, message: source.Message, kind: checkLookup, reads: parseReads(source.Reads), source: source}, source.Path)
		}
	}
	for index := range h.options.Refine {
		refinement := &h.options.Refine[index]
		add(check{key: refinement.Key, path: refinement.Path, message: refinement.Message, kind: checkRefine, reads: parseReads(refinement.Reads), refinement: refinement}, refinement.Path)
	}
	return checks
}

type target struct {
	path  []any
	value any
}

// expand gives the concrete paths a check's steps reach in a value, with the value at each.
func expand(value any, steps []step, path []any, found []target) []target {
	if value == absent {
		return found
	}
	if len(steps) == 0 {
		return append(found, target{path: path, value: value})
	}
	s := steps[0]
	switch s.kind {
	case stepItems:
		list, _ := asList(value)
		for index, item := range list {
			found = expand(item, steps[1:], appendPath(path, index), found)
		}
	case stepValues:
		object := asMap(value)
		for _, key := range sortedKeys(object) {
			found = expand(object[key], steps[1:], appendPath(path, key), found)
		}
	case stepIndex:
		if list, ok := asList(value); ok && s.index < len(list) {
			found = expand(list[s.index], steps[1:], appendPath(path, s.index), found)
		}
	default:
		if object := asMap(value); object != nil {
			if child, ok := object[s.key]; ok {
				found = expand(child, steps[1:], appendPath(path, s.key), found)
			}
		}
	}
	return found
}

// foundChoice reports whether a lookup found a choice: anything but nil and false.
func foundChoice(answer any) bool {
	return answer != nil && answer != false
}

func (h *Handle) runChecks(ctx context.Context, original any, answer any, given featurevisor.Context, r *run, at located, checks []check) (Result, error) {
	// Made before the checks run side by side, which read it.
	r.matcherFunc()
	ruleIssues := append([]Issue{}, r.issues...)
	// In a view from the root, a field's checks see the whole input with the value in its place,
	// as they would validating the schema, and the issues of the fields they read hold them back.
	input := at.input
	// The rules' issues of the whole input are worked out only for a check that reads other fields.
	var readIssues []Issue
	found := false
	whole := h.inRootView()
	issuesRead := func() []Issue {
		if !found {
			found = true
			readIssues = ruleIssues
			if whole {
				readIssues = h.rootRuleIssues(at.input, given)
			}
		}
		return readIssues
	}
	refused := &pathTree{}
	for _, issue := range ruleIssues {
		refused.add(issue.Path)
	}
	if input == absent {
		input = nil
	}
	info := CheckInfo{Input: input, Context: r.info().Context()}

	type job struct {
		check  check
		target target
	}
	jobs := []job{}
	// A check runs only for a field the value's rules have now, so none runs in a variant the context
	// does not offer, as none runs behind a rule issue.
	s := h.store()
	walkNow := &walk{value: at.value, from: 0, adjust: adjusterIn(r, s)}
	applies := func(path []any) bool {
		if len(path) == 0 {
			return true
		}
		field, ok := locate(s, at.node, stepsOf(path), at.lookup, walkNow)
		return ok && !field.excluded
	}
	for _, c := range checks {
		// An issue in a field the check reads holds back every target, so it is looked for once.
		if len(c.reads) > 0 && readsBlocked(c, issuesRead()) {
			continue
		}
		// A check sees what the rules do, so none runs for a field that is excluded or blank.
		if at.excluded {
			continue
		}
		for _, t := range expand(at.value, c.steps, []any{}, nil) {
			if refused.reaches(t.path) || !applies(t.path) {
				continue
			}
			jobs = append(jobs, job{check: c, target: t})
		}
	}
	// A validation already cancelled asks nothing that can answer later, such as a service, and gives the
	// context's error, since without its checks it cannot say the value passes.
	if len(jobs) > 0 {
		if err := ctx.Err(); err != nil {
			return Result{Value: original, Issues: ruleIssues}, err
		}
	}
	// Each check's issues keep their place, whatever order answers arrive in.
	outcomes := make([]Code, len(jobs))
	// What a failed check gave for its message.
	extras := make([]map[string]any, len(jobs))
	// The error a check panicked with or returned, which fails closed and is told once.
	failures := make([]error, len(jobs))
	// Checks on one place run in order and stop at the first that fails, so a typo the first finds is
	// never sent to the service the second asks. Places run side by side.
	places := map[string][]int{}
	order := []string{}
	for index, current := range jobs {
		key := stringify(plain(current.target.path))
		if _, found := places[key]; !found {
			order = append(order, key)
		}
		places[key] = append(places[key], index)
	}
	var group sync.WaitGroup
	for _, key := range order {
		group.Add(1)
		go func(indexes []int) {
			defer group.Done()
			for _, index := range indexes {
				if !runCheck(ctx, jobs[index].check, jobs[index].target, info, &outcomes[index], &extras[index], &failures[index]) {
					return
				}
			}
		}(places[key])
	}
	group.Wait()
	if err := ctx.Err(); err != nil && len(jobs) > 0 {
		return Result{Value: original, Issues: ruleIssues}, err
	}
	issues := ruleIssues
	for index, outcome := range outcomes {
		if outcome != "" {
			if failures[index] != nil {
				h.store().fail(failure{code: "schema_check_error", schema: h.key, check: jobs[index].check.key, path: jobs[index].check.path, err: failures[index]})
			}
			issues = append(issues, h.reportCheck(r, at, outcome, jobs[index].check, jobs[index].target.path, extras[index])...)
		}
	}
	if len(issues) == 0 {
		return Result{Value: answer}, nil
	}
	return Result{Value: original, Issues: issues}, nil
}

// runCheck runs one check on one target and says whether it passed, so the checks after it on the same
// place may run. A check that panics, with nil too, which recover reports as nothing when GODEBUG has
// panicnil=1, fails closed.
func runCheck(ctx context.Context, c check, t target, info CheckInfo, outcome *Code, params *map[string]any, failure *error) (passed bool) {
	completed := false
	defer func() {
		if completed {
			return
		}
		panicked := recover()
		*outcome = CodeRefineError
		if err, isError := panicked.(error); isError {
			*failure = err
		} else {
			*failure = fmt.Errorf("check panicked with %v", panicked)
		}
		passed = false
	}()
	if c.kind == checkRefine {
		var ok bool
		var err error
		var more map[string]any
		if c.refinement.Verify != nil {
			ok, more, err = c.refinement.Verify(ctx, t.value, info)
		} else {
			ok, err = c.refinement.Check(ctx, t.value, info)
		}
		completed = true
		if err != nil {
			*outcome, *failure = CodeRefineError, err
			return false
		}
		if !ok {
			// An issue's params hold JSON values only, so every SDK and a server's response can carry them.
			if stray := strayParam(more); stray != "" {
				*outcome, *failure = CodeRefineError, fmt.Errorf("check %q gave params that hold more than JSON values, at %s", c.key, stray)
				return false
			}
			*outcome, *params = CodeRefine, more
			return false
		}
		return true
	}
	found, err := c.source.Lookup(ctx, t.value, info)
	completed = true
	if err != nil {
		*outcome, *failure = CodeRefineError, err
		return false
	}
	if !foundChoice(found) {
		*outcome = CodeEnum
		return false
	}
	return true
}

// readsBlocked reports whether an issue sits at or inside a field the check reads.
func readsBlocked(c check, readIssues []Issue) bool {
	for _, read := range c.reads {
		for _, issue := range readIssues {
			if matchesSteps(issue.Path, read) {
				return true
			}
		}
	}
	return false
}

// rootRuleIssues gives the schema's own rules on a whole input, untranslated, for knowing which fields have issues.
func (h *Handle) rootRuleIssues(input any, given featurevisor.Context) []Issue {
	_, validate, found := h.store().resolve(h.key)
	if !found {
		return nil
	}
	var issues []Issue
	h.evaluated(given, func(r *run) {
		validate(input, r, position{path: []any{}})
		issues = r.issues
	})
	return issues
}

func (h *Handle) reportCheck(r *run, at located, code Code, c check, path []any, extra map[string]any) []Issue {
	s := h.store()
	var found lookup
	steps := stepsOf(path)
	// The field as the value's mutations leave it, as the rules' issues name it, so one a mutation adds has its title.
	walked := &walk{value: at.value, from: 0, adjust: adjusterIn(r, s)}
	field, ok := locate(s, at.node, steps, at.lookup, walked)
	if ok {
		// An item without a title of its own takes its list's, as the rules' issues do.
		title := titleOf(field.node, s)
		if title == "" {
			title = listTitleOf(s, at.node, steps, walked)
		}
		// A field's own handle can be of a list inside the one with the title.
		if title == "" && !slices.ContainsFunc(path, func(part any) bool { _, isIndex := part.(int); return !isIndex }) {
			title = at.lookup.listTitle
		}
		found = lookup{mpath: field.mpath, scopes: field.scopes, title: title, valueKey: openKeyOf(append(append([]step{}, h.steps...), steps...), field.mpath)}
	} else {
		mpath := append([]string{}, at.lookup.mpath...)
		for _, part := range path {
			mpath = append(mpath, partText(part))
		}
		found = lookup{mpath: mpath, scopes: at.lookup.scopes}
	}
	params := map[string]any{}
	if c.kind == checkRefine {
		// What a refinement that failed gave for its message, never over refine or title.
		for name, value := range extra {
			if name != "refine" && name != "title" {
				params[name] = value
			}
		}
		params["refine"] = c.key
	} else {
		params["optionSource"] = c.key
	}
	own := c.message
	if code == CodeRefineError {
		own = ""
	}
	reporting := &run{schema: r.schema, sources: r.sources, translate: r.translate, match: r.matcherFunc()}
	reportOwn(reporting, position{path: path, lookup: found}, code, params, own)
	translateIssues(reporting, 0)
	return reporting.issues
}

// Field gives the handle for a field at a path, such as "address.city", "items[].name" or "labels.*".
func (h *Handle) Field(path string) *Handle {
	return h.handle(path, func() []step { return parsePath(path) })
}

// child gives the handle for one of an object's fields by its key, the same
// handle Field gives when the key reads as itself, and its own for a key such as
// "a.b", "*" or "2024", which a path would read otherwise.
func (h *Handle) child(key string) *Handle {
	if readsAsKey(key) {
		return h.Field(key)
	}
	return h.handle("\x00"+key, func() []step { return []step{{kind: stepKey, key: key}} })
}

func (h *Handle) handle(id string, more func() []step) *Handle {
	h.mu.Lock()
	defer h.mu.Unlock()
	if field, found := h.handles[id]; found {
		return field
	}
	steps := append(append([]step{}, h.steps...), more()...)
	field := newHandle(h.schemas, h.key, h.options, steps, h.view)
	field.formMessages = h.formMessages
	// A path a request names can be any length, so one past the form name's bound is made and not kept.
	if len(id) > maxFormName {
		return field
	}
	// A long lived handle can be asked for any row a request names, so what it keeps is bounded.
	if h.handles == nil || len(h.handles) >= maxFieldHandles {
		h.handles = map[string]*Handle{}
	}
	h.handles[id] = field
	return field
}

// WithInput gives the same handle with an input, such as the values a form has
// so far: its members describe the rules with every mutation whose conditions
// match that input, and the context, applied at every depth. It answers for the
// input as it is now, so make another when a value changes rather than changing
// the input it was given. One made from a view keeps that view's context, under the one given.
func (h *Handle) WithInput(input any, options ...ValidateOptions) *Handle {
	context := contextOf(options)
	if h.view != nil && h.view.context != nil {
		context = h.contextFor(context)
	}
	if input != absent {
		input = plain(input)
	}
	// A field of a view keeps the view's whole input, with this field's value in its place, so the
	// mutations around it still see the rest. One that names no single place starts at itself.
	values, from := input, len(h.steps)
	if h.view != nil {
		inside := h.steps[h.view.from:]
		placeable := true
		for _, each := range inside {
			placeable = placeable && (each.kind == stepKey || each.kind == stepIndex)
		}
		if placeable {
			if placed, ok := place(h.view.values, inside, input); ok {
				values, from = placed, h.view.from
			}
		}
	}
	field := newHandle(h.schemas, h.key, h.options, h.steps, &view{values: values, context: context, from: from})
	field.formMessages = h.formMessages
	return field
}

// Reads gives the fields, relative to this handle, that its mutations' and issues' conditions read.
func (h *Handle) Reads() []string {
	reads, _ := h.derive("reads", false, func(described, resolver) any {
		return readsOf(h.written(), h.store())
	}).([]string)
	if reads == nil {
		reads = []string{}
	}
	// On the schema's handle, what its checks in code and option sources name in their Reads is read too.
	var extra []string
	for _, each := range h.checkPaths() {
		for _, steps := range each.reads {
			if read := canonicalRead(steps); !slices.Contains(reads, read) && !slices.Contains(extra, read) {
				extra = append(extra, read)
			}
		}
	}
	if len(extra) == 0 {
		return reads
	}
	return append(append([]string{}, reads...), extra...)
}

// checkPath is the field a check or an option source is for, and what it says it reads.
type checkPath struct {
	target string
	steps  []step
	reads  [][]step
}

// checkPaths gives the paths of the checks of the schema's handle, read once per handle.
func (h *Handle) checkPaths() []checkPath {
	if len(h.steps) > 0 || h.options == nil {
		return nil
	}
	h.pathsOnce.Do(func() {
		add := func(path string, reads []string) {
			steps := parsePath(path)
			h.paths = append(h.paths, checkPath{target: formatSteps(steps), steps: steps, reads: parseReads(reads)})
		}
		for _, source := range h.options.OptionSources {
			add(source.Path, source.Reads)
		}
		for _, refinement := range h.options.Refine {
			add(refinement.Path, refinement.Reads)
		}
	})
	return h.paths
}

// Hash gives the hash the build wrote for the schema, which names the rules that answer, or empty
// when the datafile has no such schema. A field's handle gives its schema's.
func (h *Handle) Hash() string {
	hash, _ := h.store().entry(h.key)["hash"].(string)
	return hash
}

// Version gives text that changes whenever the same value could validate otherwise: with a datafile
// that changes the schema, and with the context or the sticky values its rules read. A form that
// validates again when it does refuses an amount typed before its limit arrived.
func (h *Handle) Version() string {
	s := h.store()
	var context featurevisor.Context
	if h.view != nil {
		context = h.view.context
	}
	text, isText := s.contextualVersion(h.key, context).(string)
	if !isText {
		return s.api.GetRevision()
	}
	return text
}

// Dependents gives the fields, relative to this handle, whose rules read the field at path, so a form validates
// them again when it changes: where a mutation's or an issue entry's conditions read it, the fields that
// mutation changes and the field that entry reports at, matching now or not. A field told of what is inside
// it, such as a list whose items may not repeat, is one of what is inside. A row's path, such as
// items.2.room, gives that row's fields, items.2.price, and a key of an open object that key's. After what
// reads the path itself come what reads around it, the nearest prefix first, what reads inside it, bar the
// fields at or inside the path, and then the fields of checks in code and option sources.
func (h *Handle) Dependents(path string) []string {
	own := parsePath(path)
	// No form holds a field so deep, so a path a request makes up costs nothing.
	if len(own) > maxPathSteps {
		return []string{}
	}
	known, _ := h.derive("dependents", false, func(described, resolver) any {
		return dependentsOf(h.written(), h.store())
	}).(*dependents)
	general := withOpenKeys(own, h.written(), h.store())
	read := canonicalRead(general)
	list := &orderedSet{list: []string{}}
	if known != nil {
		for _, dependent := range namedBy(&known.index, own, general, read) {
			list.add(dependent)
		}
	}
	// What a check in code or an option source reads makes its field one to validate again, named as the
	// check names it. One that reads its own field across rows or keys, such as a unique email, makes
	// the fields of the others dependents. A check can name any one row or key, which a schema's rules
	// cannot, so its paths are compared by step.
	checks := h.checkPaths()
	if len(checks) == 0 {
		return list.list
	}
	changed := parseReads(list.list)
	var reached [][]step
	if known != nil {
		reached = parseReads(namedBy(&known.reaching, own, general, read))
	}
	// A check also waits while a field it reads, or its own, is malformed, so what changes the rules
	// there changes its answer.
	waitsFor := func(steps []step) bool {
		return slices.ContainsFunc(changed, func(field []step) bool { return len(field) >= len(steps) && meets(steps, field) }) ||
			slices.ContainsFunc(reached, func(field []step) bool { return meets(steps, field) })
	}
	// Asked for every row or key at once, the field of the others is the field itself.
	others := slices.ContainsFunc(own, func(s step) bool { return s.kind == stepItems || s.kind == stepValues })
	readsChange := func(at []step) bool { return meets(at, own) || waitsFor(at) }
	for _, each := range checks {
		if list.has[each.target] || (startsWith(each.steps, own) && !(others && each.target == read)) {
			continue
		}
		if slices.ContainsFunc(each.reads, readsChange) ||
			(len(each.steps) < len(own) && meets(each.steps, own)) ||
			waitsFor(each.steps) {
			list.add(each.target)
		}
	}
	return list.list
}

// namedBy gives what an index names for a change at a path, each placed by the path's rows and keys.
// general is the path with * for the keys an open object does not list, and read is how rules name it.
func namedBy(index *pathIndex, own []step, general []step, read string) []string {
	named := []string{}
	at := func(into []string, key string) []string {
		targets := index.targets(key)
		if len(targets) == 0 {
			return into
		}
		keySteps := parsePath(key)
		for _, dependent := range targets {
			into = append(into, placeDependent(dependent, keySteps, own))
		}
		return into
	}
	self := formatSteps(own)
	for _, dependent := range at(nil, read) {
		if dependent != self {
			named = append(named, dependent)
		}
	}
	// A change inside what a rule reads changes what it reads, so what reads around this field is a
	// dependent too, the nearest first and never the whole value. Only the prefixes are looked up.
	others := []string{}
	for length := len(own) - 1; length > 0; length-- {
		others = at(others, canonicalRead(general[:length]))
	}
	// A change here changes everything inside it, so what reads a field inside is a dependent too,
	// except the fields at or inside this one, which validating it covers.
	readSteps := parsePath(read)
	for _, key := range index.keys {
		if isInside(key, read) && startsWith(parsePath(key), readSteps) {
			others = at(others, key)
		}
	}
	for _, dependent := range others {
		if !startsWith(parsePath(dependent), own) {
			named = append(named, dependent)
		}
	}
	seen := orderedSet{list: []string{}}
	for _, dependent := range named {
		seen.add(dependent)
	}
	return seen.list
}

// meets reports whether steps lead to, around or inside what others do, where [] is every index and
// * every key.
func meets(steps []step, others []step) bool {
	for at := 0; at < len(steps) && at < len(others); at++ {
		if !reachesStep(steps[at], others[at]) && !reachesStep(others[at], steps[at]) {
			return false
		}
	}
	return true
}

// Progress gives every field required now, relative to this handle, under the mutations that match
// its input and context, inside the objects and rows the input holds, by dots with each row's index,
// and those of them without a value. It describes, and validates nothing. Without an input, the
// fields the value itself requires, all missing.
func (h *Handle) Progress() Progress {
	progress, _ := h.derive("progress", false, func(described, resolver) any {
		s := h.store()
		root, _, found := s.resolve(h.key)
		if !found {
			return Progress{Required: []string{}, Missing: []string{}}
		}
		var context featurevisor.Context
		if h.view != nil {
			context = h.view.context
		}
		result := Progress{Required: []string{}, Missing: []string{}}
		changes := s.changes()
		s.read(h.key, context, func(given access) {
			matching := s.adjuster(given.matcher())
			adjust := matching
			var w *walk
			if h.view != nil {
				adjust = adjustOnce(matching, h.sharedOf(h.view, changes).adjusted)
				w = &walk{value: h.valuesOf(h.view, root, adjust, changes), from: h.view.from, adjust: adjust}
			}
			field, ok := locate(s, root, h.steps, lookup{}, w)
			if !ok {
				return
			}
			var value any = map[string]any{}
			if h.view != nil {
				value = field.value
			}
			result = progressOf(field.node, value, adjust, s, given.scope.Read)
		})
		return result
	}).(Progress)
	if progress.Required == nil {
		return Progress{Required: []string{}, Missing: []string{}}
	}
	return progress
}

// Excluded reports whether the field does not apply now, itself or with one it sits in: not judged,
// and not sent.
func (h *Handle) Excluded() bool {
	excluded, _ := h.derive("excluded", true, func(d described, _ resolver) any { return d.excluded }).(bool)
	return excluded
}

// Payload gives, in a view, its input as the rules read it, before validating: without fields that
// are excluded or blank, and with text trimmed where rules say, such as for a draft. Nothing else
// changes, and the input itself never does. What Validate answers with is this, judged too. It is
// nil outside a view, and for a field that is not there.
func (h *Handle) Payload() any {
	payload := h.derive("payload", true, func(d described, _ resolver) any { return d.value })
	if payload == absent {
		return nil
	}
	return payload
}

// maxStartingRounds is how often defaults are read again under what they gave. Two that depend on each other never settle.
const maxStartingRounds = 10

// copied gives a copy of a value from the datafile, which every handle shares, for a form to change.
func copied(value any) any {
	switch v := value.(type) {
	case []any:
		list := make([]any, len(v))
		for index, item := range v {
			list[index] = copied(item)
		}
		return list
	case map[string]any:
		object := make(map[string]any, len(v))
		for key, item := range v {
			object[key] = copied(item)
		}
		return object
	}
	return value
}

// sameStart reports whether two starting values are the same, where absent is one that is not there.
func sameStart(first any, second any) bool {
	if first == absent || second == absent {
		return first == second
	}
	return same(first, second)
}

// StartingValues gives the values a form starts with: what a saved record holds, then each field's
// default for the keys it lacks. A key the schema does not have is left out, such as the record's id,
// which would fail the form. A field saved as null starts empty rather than from its default. A
// default can follow what another field starts with, as its mutation says, so they are read again
// under the values they gave until they give the same. It changes nothing it is given, and checks
// nothing. Pass no saved record, or nil, for a form nobody has filled.
func (h *Handle) StartingValues(saved any, options ...ValidateOptions) any {
	// Nothing says which of a record's keys are the schema's before a datafile has it.
	if h.store().entry(h.key) == nil {
		return map[string]any{}
	}
	var above []string
	if len(h.steps) == 0 {
		above = []string{h.key}
	}
	var given any = absent
	if saved != nil {
		given = plain(saved)
	}
	start := func(values any) any {
		return h.WithInput(values, options...).start(given, above, false, false)
	}
	values := start(given)
	for round := 1; round < maxStartingRounds; round++ {
		next := start(values)
		if sameStart(next, values) {
			break
		}
		values = next
	}
	if values == absent {
		if h.RenderAs() == RenderAsObject {
			return map[string]any{}
		}
		return nil
	}
	return values
}

// start gives what this field starts with, from its saved value or its default, or absent for neither.
// above holds the schemas it sits in, by key. One that comes back to itself, such as a tree, starts
// one level deep where nothing is saved, with what a default written in it holds left as it is, and
// goes no deeper than validating does where it is saved.
func (h *Handle) start(saved any, above []string, written bool, optional bool) any {
	references, _ := h.derive("references", true, func(d described, resolve resolver) any {
		return referencesOf(d.node, resolve)
	}).([]string)
	if written || saved == absent {
		for _, key := range references {
			if slices.Contains(above, key) {
				return saved
			}
		}
	}
	if len(above) >= maxReferenceDepth {
		return saved
	}
	above = append(append([]string{}, above...), references...)
	given := saved
	if saved == absent {
		given = absent
		if defaults, hasDefault := h.Annotations()["default"]; hasDefault {
			given = copied(defaults)
		}
	}
	written = written || saved == absent
	// Saved as nothing, which a form shows as an empty input, and never as the default.
	if given == nil {
		return absent
	}
	renderAs := h.RenderAs()
	if list, isList := given.([]any); renderAs == RenderAsList && isList {
		rows := make([]any, len(list))
		for index, row := range list {
			if row == nil {
				rows[index] = row
			} else {
				rows[index] = h.Field(strconv.Itoa(index)).start(row, above, written, false)
			}
		}
		return rows
	}
	if renderAs != RenderAsObject {
		return given
	}
	object, isObject := given.(map[string]any)
	if given != absent && !isObject {
		return given
	}
	values := map[string]any{}
	// An object nothing was saved for starts only where the object around it requires it.
	constraints := h.FieldConstraints()
	keep := func(key string, value any, listed bool) {
		if value == nil {
			return
		}
		held, has := constraints[key]
		optional := listed && !(has && held.Required)
		child := h.child(key)
		// An optional object saved with no value once read, as a form keeps an untouched group, starts as
		// one nothing was saved for, as validating reads it as absent.
		if optional && child.readsAsNothing(value) {
			value = absent
		}
		if own := child.start(value, above, written, optional); own != absent {
			values[key] = own
		}
	}
	keys := h.fieldKeys()
	listed := map[string]bool{}
	for _, key := range keys {
		listed[key] = true
		if value, found := object[key]; found {
			keep(key, value, true)
		} else {
			keep(key, absent, true)
		}
	}
	// Any other key is one the schema allows, or one it would refuse the whole form for. Somebody added it,
	// so it stays whatever it holds.
	if isObject {
		if open, _ := h.derive("open", true, func(d described, resolve resolver) any { return allowsOtherKeys(d.node, resolve) }).(bool); open {
			for _, key := range sortedKeys(object) {
				if !listed[key] {
					keep(key, object[key], false)
				}
			}
		}
	}
	if isObject || (!optional && len(values) > 0) {
		return values
	}
	return absent
}

// Annotations gives its annotations, over those of a schema its field references.
func (h *Handle) Annotations() map[string]any {
	annotations, _ := h.derive("annotations", true, func(d described, resolve resolver) any {
		own := merged(annotationsOf(d.node, resolve, nil))
		if d.readOnly && own["readOnly"] != true {
			own["readOnly"] = true
		}
		return own
	}).(map[string]any)
	if annotations == nil {
		return map[string]any{}
	}
	return annotations
}

// fieldKeys gives the keys of an object's fields, in its order.
func (h *Handle) fieldKeys() []string {
	keys, _ := h.derive("fieldKeys", true, func(d described, resolve resolver) any { return fieldKeysOf(d.node, resolve) }).([]string)
	if keys == nil {
		return []string{}
	}
	return keys
}

// Fields gives an object's fields' handles, in its order, or none for any other value.
func (h *Handle) Fields() []*Handle {
	fields := []*Handle{}
	for _, key := range h.fieldKeys() {
		fields = append(fields, h.child(key))
	}
	return fields
}

// Constraints gives the HTML validation attributes its rules imply, with required from the object it sits in.
func (h *Handle) Constraints() FieldConstraints {
	constraints, _ := h.derive("constraints", true, func(d described, resolve resolver) any { return constraintsOf(d.node, d.required, resolve) }).(FieldConstraints)
	return constraints
}

// FieldConstraints gives an object's fields' constraints by dot path, such as "address.city", or none for any other value.
func (h *Handle) FieldConstraints() map[string]FieldConstraints {
	constraints, _ := h.derive("fieldConstraints", true, func(d described, resolve resolver) any { return fieldConstraintsOf(d.node, resolve) }).(map[string]FieldConstraints)
	if constraints == nil {
		return map[string]FieldConstraints{}
	}
	return constraints
}

// Options gives the choices the field allows, in the order its rules list them, empty when it lists none.
func (h *Handle) Options() []Option {
	options, _ := h.derive("options", true, func(d described, resolve resolver) any { return optionsOf(d.node, resolve) }).([]Option)
	if options == nil {
		return []Option{}
	}
	return options
}

// FieldOptions gives an object's fields' choices by dot path, for the fields that list some.
func (h *Handle) FieldOptions() map[string][]Option {
	options, _ := h.derive("fieldOptions", true, func(d described, resolve resolver) any { return fieldOptionsOf(d.node, resolve) }).(map[string][]Option)
	if options == nil {
		return map[string][]Option{}
	}
	return options
}

// Option gives the schema's own choice for a value, and whether there is one.
func (h *Handle) Option(value any) (Option, bool) {
	value = plain(value)
	for _, option := range h.Options() {
		if same(option.Value, value) {
			return option, true
		}
	}
	return Option{}, false
}

// RenderAs gives what the rules say the field renders as, for choosing an input, or empty for a oneOf of shapes.
func (h *Handle) RenderAs() RenderAs {
	renderAs, _ := h.derive("renderAs", true, func(d described, resolve resolver) any { return renderAsOf(d.node, resolve, nil) }).(RenderAs)
	return renderAs
}

// FromFormData reads what a browser posts, each name by the type of the field it leads to, under
// the mutations that match in a view, for Validate to check. Names are paths as Field takes them.
// Give it the raw application/x-www-form-urlencoded body as a string, which is read in the order
// posted, or what net/http parsed: url.Values (r.PostForm) or a map[string][]string. Those keep no
// order across names, so they are read in name order, the values of a name in the order posted.
func (h *Handle) FromFormData(data any, options ...ValidateOptions) any {
	entries := entriesOf(data)
	// It starts from no input at its own place, whatever a view holds there, so a body reads the same
	// however it is reached. Around a field of a view, the view's input stays.
	reading, places := h.WithInput(absent, options...).readForm(entries, nil)
	// Mutations can bring fields a form posts, such as a variant for business accounts, and the variant
	// a value chooses says how a field several share reads, so it is read again under a view of what it
	// read, until a reading comes back. Readings that go round stop at the first one seen again.
	if !h.store().readsFormAgain(h.key) {
		return reading
	}
	seen := []string{textOf(reading)}
	for round := 1; round < maxStartingRounds; round++ {
		reading, places = h.WithInput(reading, options...).readForm(entries, places)
		text := textOf(reading)
		if slices.Contains(seen, text) {
			break
		}
		seen = append(seen, text)
	}
	return reading
}

// readForm gives what a form posted, read in this handle's view, whose input is the last reading: each
// name is found as validating walks to it, under the mutations that match the last reading and the
// context, in the variant it chooses. rows says where the last reading's rows sit.
func (h *Handle) readForm(entries []formEntry, rows *rowPlaces) (any, *rowPlaces) {
	s := h.store()
	root, _, found := s.resolve(h.key)
	if !found {
		return map[string]any{}, nil
	}
	var value any = map[string]any{}
	var places *rowPlaces
	changes := s.changes()
	s.read(h.key, h.view.context, func(given access) {
		adjust := adjustOnce(s.adjuster(given.matcher()), h.sharedOf(h.view, changes).adjusted)
		field, ok := locate(s, root, h.steps, lookup{}, &walk{value: h.valuesOf(h.view, root, adjust, changes), from: h.view.from, adjust: adjust})
		if !ok {
			return
		}
		var read reader
		if s.readsValues(h.key) {
			read = given.scope.Read
		}
		value, places = readFormData(field.node, entries, s, formWalk{value: field.value, adjust: adjust, rows: rows, read: read})
	})
	return value, places
}

// source gives the option source for this handle's field, the first whose path names it, or names the items of the list it is.
func (h *Handle) source(search bool) *OptionSource {
	if h.options == nil {
		return nil
	}
	for index := range h.options.OptionSources {
		source := &h.options.OptionSources[index]
		if (search && source.Search == nil) || (!search && source.Lookup == nil) {
			continue
		}
		sourceSteps := parsePath(source.Path)
		exact := len(sourceSteps) == len(h.steps)
		holder := len(sourceSteps) == len(h.steps)+1 && sourceSteps[len(h.steps)].kind == stepItems
		if !exact && !holder {
			continue
		}
		reached := true
		for index, own := range h.steps {
			reached = reached && reachesStep(sourceSteps[index], own)
		}
		if reached {
			return source
		}
	}
	return nil
}

// CanSearch reports whether an option source suggests choices for this field.
func (h *Handle) CanSearch() bool { return h.source(true) != nil }

// optionOf reads an Option, or a pointer to one, that a source gives as a choice, since its fields have no JSON names to decode.
func optionOf(item any) (Option, bool) {
	switch given := item.(type) {
	case Option:
		return given, true
	case *Option:
		if given != nil {
			return *given, true
		}
	}
	return Option{}, false
}

// ErrInvalidSuggestion is returned by Search when a source suggests a map without a "value".
var ErrInvalidSuggestion = errors.New("option sources must suggest values, or maps with a value")

// Search gives suggestions from the field's option source for a query, empty without a source that searches.
func (h *Handle) Search(ctx context.Context, query string, options ...ValidateOptions) ([]Option, error) {
	source := h.source(true)
	if source == nil {
		return []Option{}, nil
	}
	answer, err := source.Search(ctx, query, h.sourceInfo(contextOf(options)))
	if err != nil {
		return nil, err
	}
	suggestions := make([]Option, 0, len(answer))
	for _, item := range answer {
		if given, isOption := optionOf(item); isOption {
			suggestions = append(suggestions, newOption(plain(given.Value), asMap(plain(given.Fields))))
			continue
		}
		item = plain(item)
		object := asMap(item)
		if object == nil {
			suggestions = append(suggestions, newOption(item, nil))
			continue
		}
		// A map without a value, such as {id, name}, would vanish from the list unseen.
		value, found := object["value"]
		if !found {
			return nil, fmt.Errorf("source %q: %w", source.Key, ErrInvalidSuggestion)
		}
		suggestions = append(suggestions, newOption(value, object))
	}
	return suggestions, nil
}

// Lookup gives the choice for a value: the schema's own, or else the one the field's option source finds, and whether there is one.
func (h *Handle) Lookup(ctx context.Context, value any, options ...ValidateOptions) (Option, bool, error) {
	if own, found := h.Option(value); found {
		return own, true, nil
	}
	source := h.source(false)
	if source == nil {
		return Option{}, false, nil
	}
	value = plain(value)
	answer, err := source.Lookup(ctx, value, h.sourceInfo(contextOf(options)))
	if err != nil || !foundChoice(answer) {
		return Option{}, false, err
	}
	if given, isOption := optionOf(answer); isOption {
		return newOption(value, asMap(plain(given.Fields))), true, nil
	}
	return newOption(value, asMap(plain(answer))), true, nil
}

func (h *Handle) sourceInfo(given featurevisor.Context) CheckInfo {
	s := h.store()
	root, _, found := s.resolve(h.key)
	var info CheckInfo
	changes := s.changes()
	s.read(h.key, h.contextFor(given), func(call access) {
		info.Context = call.context
		if h.view != nil && found {
			// A context of this call's own reads the input for this call alone.
			v := h.view
			if given != nil {
				v = &view{values: v.values, context: v.context, from: v.from}
			}
			if input := h.valuesOf(v, root, s.adjuster(call.matcher()), changes); input != absent {
				info.Input = input
			}
		}
	})
	return info
}

// Subscribe calls back when Version changes, until unsubscribed: with a datafile that changes the schema, and
// with a change of the context or the sticky values its rules read.
func (h *Handle) Subscribe(listener func()) featurevisor.Unsubscribe {
	var mu sync.Mutex
	version := h.Version()
	return h.schemas.listen(func() {
		next := h.Version()
		mu.Lock()
		changed := next != version
		version = next
		mu.Unlock()
		if changed {
			listener()
		}
	})
}

// ParseAs validates a value as Parse does, then decodes the value Parse answers with, never the input,
// into a T through encoding/json, so a handler reads a request struct whether or not the rules changed
// the value. It returns a *Error when the value fails, and a *DecodeError when it passes and
// does not fit T.
func ParseAs[T any](handle *Handle, value any, options ...ValidateOptions) (T, error) {
	var typed T
	parsed, err := handle.Parse(value, options...)
	if err != nil {
		return typed, err
	}
	// The value Parse answers with is what the rules read, which is T itself when they read all of it as given.
	if already, ok := parsed.(T); ok {
		return already, nil
	}
	encoded, err := json.Marshal(parsed)
	if err == nil {
		err = json.Unmarshal(encoded, &typed)
	}
	if err != nil {
		var none T
		return none, &DecodeError{Schema: handle.key, Err: err}
	}
	return typed, nil
}

// strayParam gives the first param a check gave that holds more than JSON values, such as a function, a
// time or NaN, or empty. A typed list or map, such as []string, holds them where its items do.
func strayParam(params map[string]any) string {
	for _, key := range sortedKeys(params) {
		if !holdsJSON(params[key], 0) {
			return key
		}
	}
	return ""
}

// holdsJSON reports whether a value is text, a finite number, a boolean, null, or a list or an object of them.
func holdsJSON(value any, depth int) bool {
	if depth > 64 {
		return false
	}
	if value == nil {
		return true
	}
	held := reflect.ValueOf(value)
	if _, writesItself := value.(json.Marshaler); writesItself {
		return false
	}
	switch held.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	case reflect.Float32, reflect.Float64:
		return !math.IsNaN(held.Float()) && !math.IsInf(held.Float(), 0)
	case reflect.Slice, reflect.Array:
		for index := 0; index < held.Len(); index++ {
			if !holdsJSON(held.Index(index).Interface(), depth+1) {
				return false
			}
		}
		return true
	case reflect.Map:
		if held.Type().Key().Kind() != reflect.String {
			return false
		}
		for _, key := range held.MapKeys() {
			if !holdsJSON(held.MapIndex(key).Interface(), depth+1) {
				return false
			}
		}
		return true
	}
	return false
}
