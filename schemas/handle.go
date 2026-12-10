package schemas

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// Handle is a schema's handle, or a field's. Everything it does reads the
// current datafile when it is used, so one handle stays right for the life of
// an application, and handles are safe to use from many goroutines.
type Handle struct {
	schemas      *Schemas
	key          string
	steps        []step
	path         string
	options      *HandleOptions
	formMessages map[string]map[Code]Message
	view         *view

	mu       sync.Mutex
	handles  map[string]*Handle
	compiled *compiledField
	memo     *memo
}

// view is a view's input and context, and the depth of the handle WithInput was called on, where the input sits.
type view struct {
	values  any
	context featurevisor.Context
	from    int
}

type compiledField struct {
	version  any
	validate validator
	node     any
	lookup   lookup
	required bool
}

type memo struct {
	version  any
	revision string
	// context is, in a view, the count of context and sticky changes the memo was made at.
	context uint64
	made    map[string]any
}

func newHandle(schemas *Schemas, key string, options *HandleOptions, steps []step, v *view) *Handle {
	h := &Handle{schemas: schemas, key: key, options: options, steps: steps, path: formatSteps(steps), view: v, handles: map[string]*Handle{}}
	if options != nil {
		h.formMessages = formMessages(options.Messages)
	}
	return h
}

// Key is the schema's key, such as "signUp".
func (h *Handle) Key() string { return h.key }

// Path is the field's path in its schema, such as "address.city" or "items[].name", or empty for the schema.
func (h *Handle) Path() string { return h.path }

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
// Checks in code are waited for, without a deadline.
func (h *Handle) Validate(value any, options ...ValidateOptions) Result {
	result, _ := h.ValidateContext(context.Background(), value, options...)
	return result
}

// ValidateContext validates a value, giving ctx to every check in code, which
// run concurrently. It returns ctx's error when ctx ends before they answer.
func (h *Handle) ValidateContext(ctx context.Context, value any, options ...ValidateOptions) (Result, error) {
	input := plain(value)
	given := contextOf(options)
	// The rules run in the schema's evaluation, and checks in code after it.
	r, at, found := h.answered(given, input)
	if !found {
		return Result{Value: value, Issues: r.issues}, nil
	}
	checks := h.checks()
	if len(checks) == 0 {
		return Result{Value: value, Issues: r.issues}, nil
	}
	return h.runChecks(ctx, value, input, given, r, at, checks)
}

// IsValid reports whether a value passes.
func (h *Handle) IsValid(value any, options ...ValidateOptions) bool {
	return h.Validate(value, options...).Valid()
}

// Parse returns the value, or a *ValidationError with the issues found.
func (h *Handle) Parse(value any, options ...ValidateOptions) (any, error) {
	result := h.Validate(value, options...)
	if !result.Valid() {
		return nil, &ValidationError{Schema: h.key, Issues: result.Issues}
	}
	return value, nil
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
func (h *Handle) run(context featurevisor.Context, match matcher) *run {
	info := &MessageInfo{make: func() featurevisor.Context { return context }}
	return &run{
		schema:    h.key,
		sources:   sources{form: h.formMessages, app: h.schemas.options.Messages, info: info},
		translate: h.schemas.options.Translate,
		match:     match,
	}
}

// evaluated runs the body with a run in a read of the schema, so modules see it
// and its conditions read the context they leave, for what answers nothing on
// its own, such as the issues a whole input has for checks in code.
func (h *Handle) evaluated(given featurevisor.Context, body func(r *run)) {
	h.store().read(h.key, h.contextFor(given), func(context featurevisor.Context, match matcher) {
		body(h.run(context, match))
	})
}

// answered validates a value against the schema's rules in the schema's
// evaluation, as an answer, so modules see the validation through every phase
// and observers count it, and answers from what comes back: valid drops the
// rules' issues, and an evaluation that failed, or invalid with no issue to
// show, fails the value closed with one refineError at the root, worded like
// every other issue, since no value can be shown to meet rules that could not be
// read. Once a condition failed the evaluation, nothing is worded for it.
func (h *Handle) answered(given featurevisor.Context, value any) (*run, located, bool) {
	s := h.store()
	context := h.contextFor(given)
	var r *run
	var at located
	var found bool
	reason := s.evaluate(h.key, context, func(scope featurevisor.PackageEvaluationScope, match matcher) featurevisor.PackageAnswer {
		root, rootFound := s.resolveRoot(h.key)
		r = h.run(scope.Context, match)
		r.scope = scope
		at, found = h.applyRules(value, r, root, rootFound)
		if scope.Err() != nil {
			// The answer is error whatever is answered.
			return featurevisor.PackageAnswer{}
		}
		return validationAnswer(r, root, rootFound)
	})
	if r == nil {
		r = h.run(context, func(any, featurevisor.ConditionReader) bool { return false })
	}
	r.scope = featurevisor.PackageEvaluationScope{}
	if reason == ReasonValid {
		r.issues = nil
	} else if reason == featurevisor.EvaluationReasonError || len(r.issues) == 0 {
		r.issues = nil
		found = false
		report(r, position{path: []any{}}, CodeRefineError, map[string]any{})
		translateIssues(r, 0)
	}
	return r, at, found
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
	}
	reason := ReasonInvalid
	if !rootFound {
		reason = ReasonSchemaNotFound
	}
	return featurevisor.PackageAnswer{Reason: reason, Details: EvaluationDetails{Valid: false, Hash: hash, Issues: issues}}
}

type located struct {
	validate validator
	node     any
	lookup   lookup
	// required is whether the object the field sits in requires it.
	required bool
}

// locate finds where this handle's field sits in its schema, resolved once for
// the validation, or false when the datafile lacks it. In a view, the fields
// around it read the view's values, with the value being validated in the
// field's place.
func (h *Handle) locate(value any, r *run, resolved compiledNode, found bool) (located, bool) {
	s := h.store()
	if !found {
		return located{}, false
	}
	root, validate := resolved.node, resolved.validate
	if len(h.steps) == 0 && h.view == nil {
		return located{validate: validate, node: root}, true
	}
	if h.view == nil {
		// A field's node is kept until its schema changes.
		version := s.version(h.key)
		h.mu.Lock()
		cached := h.compiled
		h.mu.Unlock()
		if cached != nil && cached.version == version {
			return located{validate: cached.validate, node: cached.node, lookup: cached.lookup, required: cached.required}, true
		}
		field, ok := locate(s, root, h.steps, nil, nil, nil)
		if !ok {
			return located{}, false
		}
		compiled := &compiledField{version: version, validate: s.compile(field.node), node: field.node, lookup: lookup{mpath: field.mpath, scopes: field.scopes}, required: field.required}
		h.mu.Lock()
		h.compiled = compiled
		h.mu.Unlock()
		return located{validate: compiled.validate, node: compiled.node, lookup: compiled.lookup, required: compiled.required}, true
	}
	w := &walk{
		value:  place(h.view.values, h.steps[h.view.from:], value),
		from:   h.view.from,
		adjust: s.adjuster(r.match),
	}
	field, ok := locate(s, root, h.steps, nil, nil, w)
	if !ok {
		return located{}, false
	}
	return located{validate: s.compile(field.node), node: field.node, lookup: lookup{mpath: field.mpath, scopes: field.scopes}, required: field.required}, true
}

func (h *Handle) applyRules(value any, r *run, root compiledNode, rootFound bool) (located, bool) {
	found, ok := h.locate(value, r, root, rootFound)
	if !ok {
		// A field the schema lacks is not a schema the datafile lacks.
		if !rootFound {
			h.store().reportMissing(h.key)
		}
		params := map[string]any{"schema": h.key}
		if len(h.steps) > 0 {
			params["field"] = h.path
		}
		report(r, position{path: []any{}}, CodeSchemaNotFound, params)
	} else if value == nil && len(h.steps) > 0 {
		// A field validated alone, as form libraries' field validators do, is absent, and fails only if required.
		if found.required {
			report(r, missingField([]any{}, found.lookup.mpath, found.lookup.scopes, found.node, h.store()), CodeRequired, map[string]any{"key": h.Name()})
		}
	} else {
		found.validate(value, r, position{path: []any{}, lookup: found.lookup})
	}
	// Last, once mutations have named their issues.
	translateIssues(r, 0)
	return found, ok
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
		// fields needs the whole input, which only a view from the schema's root holds.
		if (len(c.reads) > 0 && !h.inRootView()) || len(ownerSteps) < len(h.steps) {
			return
		}
		for index, own := range h.steps {
			if !reachesStep(ownerSteps[index], own) {
				return
			}
		}
		c.steps = ownerSteps[len(h.steps):]
		checks = append(checks, c)
	}
	for index := range h.options.OptionSources {
		source := &h.options.OptionSources[index]
		if source.Lookup != nil {
			add(check{key: source.Key, path: source.Path, message: source.Message, kind: checkLookup, reads: parseReads(source.Reads), source: source}, source.Path)
		}
	}
	for index := range h.options.Refinements {
		refinement := &h.options.Refinements[index]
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

func (h *Handle) runChecks(ctx context.Context, original any, value any, given featurevisor.Context, r *run, at located, checks []check) (Result, error) {
	ruleIssues := append([]Issue{}, r.issues...)
	// In a view from the root, a field's checks see the whole input with the value in its place,
	// as they would validating the schema, and the issues of the fields they read hold them back.
	input := value
	readIssues := ruleIssues
	if h.inRootView() {
		input = place(h.view.values, h.steps, value)
		readIssues = h.rootRuleIssues(input, given)
	}
	info := CheckInfo{Input: input, Context: r.sources.info.Context()}

	type job struct {
		check  check
		target target
	}
	jobs := []job{}
	for _, c := range checks {
		// An issue in a field the check reads holds back every target, so it is looked for once.
		if readsBlocked(c, readIssues) {
			continue
		}
		for _, t := range expand(value, c.steps, []any{}, nil) {
			if ruleBlocked(t, ruleIssues) {
				continue
			}
			jobs = append(jobs, job{check: c, target: t})
		}
	}
	// Each check's issues keep their place, whatever order answers arrive in.
	outcomes := make([]Code, len(jobs))
	// The error a check panicked with or returned, which fails closed and is told once.
	failures := make([]error, len(jobs))
	var group sync.WaitGroup
	for index, current := range jobs {
		group.Add(1)
		go func(index int, current job) {
			defer group.Done()
			// A check that panics, with nil too, which recover reports as nothing when GODEBUG has panicnil=1, fails closed.
			completed := false
			defer func() {
				if completed {
					return
				}
				panicked := recover()
				outcomes[index] = CodeRefineError
				if err, isError := panicked.(error); isError {
					failures[index] = err
				} else {
					failures[index] = fmt.Errorf("check panicked with %v", panicked)
				}
			}()
			if current.check.kind == checkRefine {
				passed, err := current.check.refinement.Check(ctx, current.target.value, info)
				if err != nil {
					outcomes[index] = CodeRefineError
					failures[index] = err
				} else if !passed {
					outcomes[index] = CodeRefine
				}
			} else {
				answer, err := current.check.source.Lookup(ctx, current.target.value, info)
				if err != nil {
					outcomes[index] = CodeRefineError
					failures[index] = err
				} else if !foundChoice(answer) {
					outcomes[index] = CodeEnum
				}
			}
			completed = true
		}(index, current)
	}
	group.Wait()
	if err := ctx.Err(); err != nil {
		return Result{Value: original, Issues: ruleIssues}, err
	}
	issues := ruleIssues
	for index, outcome := range outcomes {
		if outcome != "" {
			if failures[index] != nil {
				h.store().checkFailed(h.key, jobs[index].check.key, jobs[index].check.path, failures[index])
			}
			issues = append(issues, h.reportCheck(r, at, outcome, jobs[index].check, jobs[index].target.path)...)
		}
	}
	return Result{Value: original, Issues: issues}, nil
}

// ruleBlocked reports whether an issue of the rules sits at or inside a target.
func ruleBlocked(t target, ruleIssues []Issue) bool {
	for _, issue := range ruleIssues {
		if isAtOrInside(issue.Path, t.path) {
			return true
		}
	}
	return false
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
		r.translate = nil
		validate(input, r, position{path: []any{}})
		issues = r.issues
	})
	return issues
}

func (h *Handle) reportCheck(r *run, at located, code Code, c check, path []any) []Issue {
	s := h.store()
	var found lookup
	if field, ok := locate(s, at.node, stepsOf(path), at.lookup.mpath, at.lookup.scopes, nil); ok {
		found = lookup{mpath: field.mpath, scopes: field.scopes, title: titleOf(field.node, s)}
	} else {
		mpath := append([]string{}, at.lookup.mpath...)
		for _, part := range path {
			mpath = append(mpath, partText(part))
		}
		found = lookup{mpath: mpath, scopes: at.lookup.scopes}
	}
	params := map[string]any{"refine": c.key}
	if c.kind == checkLookup {
		params = map[string]any{"optionSource": c.key}
	}
	own := c.message
	if code == CodeRefineError {
		own = ""
	}
	reporting := &run{schema: r.schema, sources: r.sources, translate: r.translate, match: r.match}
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
	h.handles[id] = field
	return field
}

// WithInput gives the same handle with an input, such as the values a form has
// so far: its members describe the rules with every mutation whose conditions
// match that input, and the context, applied at every depth.
func (h *Handle) WithInput(input any, options ...ValidateOptions) *Handle {
	field := newHandle(h.schemas, h.key, h.options, h.steps, &view{values: plain(input), context: contextOf(options), from: len(h.steps)})
	field.formMessages = h.formMessages
	return field
}

// describe gives the node this handle describes, in a view with the matching mutations applied at every depth.
func (h *Handle) describe(v *view) (any, bool, bool) {
	s := h.store()
	root, _, found := s.resolve(h.key)
	if !found {
		return nil, false, false
	}
	if v == nil {
		field, ok := locate(s, root, h.steps, nil, nil, nil)
		return field.node, field.required, ok
	}
	// A view's mutations match in the schema's evaluation, with the view's context.
	var described any
	var required, ok bool
	s.read(h.key, v.context, func(_ featurevisor.Context, match matcher) {
		adjust := s.adjuster(match)
		var field location
		field, ok = locate(s, root, h.steps, nil, nil, &walk{value: v.values, from: v.from, adjust: adjust})
		if ok {
			described, required = resolveTree(field.node, field.value, adjust, s, nil), field.required
		}
	})
	return described, required, ok
}

// derive gives what a member derives from the node, kept until the datafile changes.
func (h *Handle) derive(kind string, make func(node any, required bool) any) any {
	s := h.store()
	if s.entry(h.key) == nil {
		return nil
	}
	version := s.version(h.key)
	revision := s.api.GetRevision()
	// A view's mutations read the context and sticky values, so its members are made again when they change.
	var changes uint64
	if h.view != nil {
		changes = s.contextVersion()
	}
	h.mu.Lock()
	current := h.memo
	if current != nil && reflect.DeepEqual(current.version, version) && current.revision == revision && current.context == changes {
		if made, found := current.made[kind]; found {
			h.mu.Unlock()
			return made
		}
	}
	h.mu.Unlock()
	node, required, _ := h.describe(h.view)
	made := make(node, required)
	h.mu.Lock()
	if h.memo == nil || !reflect.DeepEqual(h.memo.version, version) || h.memo.revision != revision || h.memo.context != changes {
		h.memo = &memo{version: version, revision: revision, context: changes, made: map[string]any{}}
	}
	h.memo.made[kind] = made
	h.mu.Unlock()
	return made
}

// Reads gives the fields, relative to this handle, that its mutations' and issues' conditions read.
func (h *Handle) Reads() []string {
	reads, _ := h.derive("reads", func(any, bool) any {
		node, _, _ := h.describe(nil)
		return readsOf(node, h.store())
	}).([]string)
	if reads == nil {
		return []string{}
	}
	return reads
}

// Annotations gives its annotations, over those of a schema its field references.
func (h *Handle) Annotations() map[string]any {
	annotations, _ := h.derive("annotations", func(node any, _ bool) any {
		found := annotationsOf(node, h.store(), nil)
		if found == nil {
			return map[string]any{}
		}
		return found
	}).(map[string]any)
	if annotations == nil {
		return map[string]any{}
	}
	return annotations
}

// fieldKeys gives the keys of an object's fields, in its order.
func (h *Handle) fieldKeys() []string {
	keys, _ := h.derive("fieldKeys", func(node any, _ bool) any { return fieldKeysOf(node, h.store()) }).([]string)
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
func (h *Handle) Constraints() Constraints {
	constraints, _ := h.derive("constraints", func(node any, required bool) any { return constraintsOf(node, required, h.store()) }).(Constraints)
	return constraints
}

// FieldConstraints gives an object's fields' constraints by dot path, such as "address.city", or none for any other value.
func (h *Handle) FieldConstraints() map[string]Constraints {
	constraints, _ := h.derive("fieldConstraints", func(node any, _ bool) any { return fieldConstraintsOf(node, h.store()) }).(map[string]Constraints)
	if constraints == nil {
		return map[string]Constraints{}
	}
	return constraints
}

// Options gives the choices the field allows, in the order its rules list them, empty when it lists none.
func (h *Handle) Options() []Option {
	options, _ := h.derive("options", func(node any, _ bool) any { return optionsOf(node, h.store()) }).([]Option)
	if options == nil {
		return []Option{}
	}
	return options
}

// FieldOptions gives an object's fields' choices by dot path, for the fields that list some.
func (h *Handle) FieldOptions() map[string][]Option {
	options, _ := h.derive("fieldOptions", func(node any, _ bool) any { return fieldOptionsOf(node, h.store()) }).(map[string][]Option)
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
	renderAs, _ := h.derive("renderAs", func(node any, _ bool) any { return renderAsOf(node, h.store(), nil) }).(RenderAs)
	return renderAs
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
	var input any
	if h.view != nil {
		input = h.view.values
	}
	var context featurevisor.Context
	h.evaluated(given, func(r *run) { context = r.sources.info.Context() })
	return CheckInfo{Input: input, Context: context}
}

// Subscribe calls back when the datafile changes this handle's schema, until unsubscribed.
func (h *Handle) Subscribe(listener func()) featurevisor.Unsubscribe {
	s := h.store()
	var mu sync.Mutex
	version := s.version(h.key)
	return h.schemas.listen(func() {
		next := s.version(h.key)
		mu.Lock()
		changed := !reflect.DeepEqual(next, version)
		version = next
		mu.Unlock()
		if changed {
			listener()
		}
	})
}
