package schemas

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime/debug"
	"sort"
	"sync"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const section = "schemas"
const moduleName = "@featurevisor/schemas"

// named holds the addresses of Featurevisor instances whose schemas module holds
// the package's name, which only one module on an instance can. Addresses, not
// instances, so an instance nobody closes is still collected. A new instance at
// a reused address only registers without the name.
var named sync.Map

// store is what a Schemas instance reads through its Featurevisor instance: the
// module API, and schemas compiled by the entry the datafile holds, so a
// datafile that changes one compiles it again and references resolve at call time.
type store struct {
	f            *featurevisor.Featurevisor
	api          featurevisor.FeaturevisorModuleApi
	removeModule featurevisor.FeaturevisorUnsubscribe
	holdsName    bool
	// forget drops what a datafile's nodes cost once a new datafile replaces it.
	forget featurevisor.Unsubscribe

	mu sync.Mutex
	// compiled holds each node's validator, for every handle of the instance, by the node's identity.
	// The node is kept beside it, so the address it is found by stays its own, and a new datafile drops
	// them after two datafiles, since Go has no weak maps to let go of the nodes of a datafile nobody holds.
	compiled map[uintptr]compiledNode
	// mutated holds a node's rules under the mutations an id names, so a view's nodes are the same maps
	// from one call to the next, and their validators are found again.
	mutated map[mutationKey]mutatedNode
	// previousCompiled and previousMutated are the generation before the last datafile. A hit there moves
	// to the current maps, so what a datafile leaves alone survives it, and what two datafiles leave unused goes.
	previousCompiled map[uintptr]compiledNode
	previousMutated  map[mutationKey]mutatedNode
	// reported and revision hold what was said for the datafile of revision, dropped for a new one.
	reported map[string]bool
	revision string
	// contextChanges counts the instance's context and sticky changes, which a view's conditions read.
	// It counts from the first view on, which is when the store starts listening.
	contextChanges uint64
	watching       bool
	watchStops     []featurevisor.Unsubscribe
}

type compiledNode struct {
	node     node
	validate validator
	// valid is what a valid validation answers modules, for a schema's root, which
	// has a hash: built once and shared by every valid validation of the entry.
	valid any
}

type mutatedNode struct {
	source node
	rules  node
}

type mutationKey struct {
	node uintptr
	id   string
}

func newStore(f *featurevisor.Featurevisor) *store {
	if f == nil {
		panic("schemas need a Featurevisor instance")
	}
	s := &store{f: f, compiled: map[uintptr]compiledNode{}, mutated: map[mutationKey]mutatedNode{}, reported: map[string]bool{}}
	address := reflect.ValueOf(f).Pointer()
	_, taken := named.LoadOrStore(address, true)
	name := ""
	if !taken {
		name = moduleName
	}
	var api *featurevisor.FeaturevisorModuleApi
	setup := func(moduleApi featurevisor.FeaturevisorModuleApi) { api = &moduleApi }
	// A module without evaluation hooks costs evaluations nothing.
	s.removeModule = f.AddModule(&featurevisor.FeaturevisorModule{Name: name, Setup: setup})
	s.holdsName = !taken
	if s.removeModule == nil && !taken {
		// A module of the same name was added by hand.
		named.Delete(address)
		s.holdsName = false
		s.removeModule = f.AddModule(&featurevisor.FeaturevisorModule{Setup: setup})
	}
	if api == nil || api.GetEntry == nil {
		s.close()
		panic("schemas need a featurevisor-go whose modules can read datafile sections")
	}
	// Validations answer through every module phase since the evaluation
	// contract, which renamed the earlier Evaluate to Read.
	if api.Read == nil || api.Evaluate == nil {
		s.close()
		panic("schemas need a featurevisor-go whose modules answer package evaluations, the release published with this one or later")
	}
	s.api = *api
	s.forget = f.On(featurevisor.EventNameDatafileSet, func(featurevisor.EventDetails) {
		s.mu.Lock()
		s.previousCompiled, s.previousMutated = s.compiled, s.mutated
		s.compiled = map[uintptr]compiledNode{}
		s.mutated = map[mutationKey]mutatedNode{}
		s.mu.Unlock()
	})
	return s
}

func (s *store) close() {
	s.mu.Lock()
	stops := s.watchStops
	s.watchStops = nil
	s.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	if s.forget != nil {
		s.forget()
	}
	if s.removeModule != nil {
		s.removeModule()
	}
	if s.holdsName {
		named.Delete(reflect.ValueOf(s.f).Pointer())
	}
}

// entry gives the entry as the datafile holds it, or nil.
func (s *store) entry(key string) node {
	value, _ := s.api.GetEntry(section, key)
	return asMap(value)
}

func (s *store) keys() []string {
	keys := s.api.GetEntryKeys(section)
	sort.Strings(keys)
	return keys
}

// version gives what changes when the schema does, through the schemas it references too, since its hash covers them.
func (s *store) version(key string) any {
	object := s.entry(key)
	if object == nil {
		return nil
	}
	if hash, ok := object["hash"].(string); ok {
		return hash
	}
	return reflect.ValueOf(object).Pointer()
}

func identity(object node) uintptr {
	return reflect.ValueOf(object).Pointer()
}

func sameMap(first map[string]any, second map[string]any) bool {
	return identity(first) == identity(second)
}

// node gives a schema's node, without compiling it.
func (s *store) node(key string) node {
	return s.entry(key)
}

// compile gives a node's validator, compiled once per node object for every handle. A datafile that
// changes a schema holds a new object for it, which compiles again, and a view's nodes are the same
// objects for the same mutations, so they compile once. References resolve when a value is validated.
func (s *store) compile(value any) validator {
	return s.compiledNode(value).validate
}

// compiledNode gives a node's validator as compile does, with the node, and for a schema's root what a
// valid validation of it answers.
func (s *store) compiledNode(value any) compiledNode {
	object := asMap(value)
	if object == nil {
		return compiledNode{validate: noValidator}
	}
	address := identity(object)
	s.mu.Lock()
	cached, found := s.compiled[address]
	if !found {
		if cached, found = s.previousCompiled[address]; found {
			s.compiled[address] = cached
		}
	}
	s.mu.Unlock()
	if found {
		return cached
	}
	compiled := compiledNode{node: object, validate: compileNode(object, s)}
	if hash, isText := object["hash"].(string); isText {
		compiled.valid = EvaluationDetails{Valid: true, Hash: hash, Issues: noIssues}
	}
	s.mu.Lock()
	s.compiled[address] = compiled
	s.mu.Unlock()
	return compiled
}

// rules gives a node's rules with the mutations an id names applied, the same map for the same node and id.
func (s *store) rules(object node, id string) (node, error) {
	key := mutationKey{node: identity(object), id: id}
	s.mu.Lock()
	cached, found := s.mutated[key]
	if !found {
		if cached, found = s.previousMutated[key]; found {
			s.mutated[key] = cached
		}
	}
	s.mu.Unlock()
	if found {
		return cached.rules, nil
	}
	rules, err := mutatedRules(object, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.mutated[key] = mutatedNode{source: object, rules: rules}
	s.mu.Unlock()
	return rules, nil
}

// resolve gives the schema's node and validator, compiled once per entry. Compiling reads only the
// nodes of the schemas it references, so a schema that references itself compiles.
func (s *store) resolve(key string) (node, validator, bool) {
	root, found := s.resolveRoot(key)
	return root.node, root.validate, found
}

// resolveRoot gives the schema's root compiled, with what a valid validation of it answers.
func (s *store) resolveRoot(key string) (compiledNode, bool) {
	object := s.entry(key)
	if object == nil {
		return compiledNode{}, false
	}
	return s.compiledNode(object), true
}

// read runs the body in a read of the schema, so modules' BeforeEvaluation sees it as it sees a getter,
// and its conditions read the context they leave. Conditions read through the SDK, so a segment means in
// a schema what it means in a flag. Nothing is observed, for what answers nothing on its own, such as a
// field's description.
func (s *store) read(schema string, context featurevisor.Context, body func(context featurevisor.Context, match matcher)) {
	s.api.Read(featurevisor.PackageEvaluationRequest{Type: "schema", Key: schema, Context: context}, func(scope featurevisor.PackageEvaluationScope) {
		body(scope.Context, matcherOf(scope))
	})
}

// evaluate runs the body in the schema's evaluation, through every module phase, as read does and then
// AfterEvaluation and ObserveEvaluation, so modules see the validation. The body answers the reason and
// details, and the reason modules leave is returned. A condition that fails, such as one reading a
// dependency cycle, makes the answer error, and the scope's Err tells the body so, which stops wording
// issues then. A panic of the application's own code in the body, such as a translator's, fails the
// evaluation and reaches the caller once modules have seen it fail, unless a condition had already failed it.
func (s *store) evaluate(schema string, context featurevisor.Context, body func(scope featurevisor.PackageEvaluationScope, match matcher) featurevisor.PackageAnswer) featurevisor.EvaluationReason {
	// thrown is the application's own panic, if one is to reach the caller: one variable, so the
	// callback captures no more than it must.
	var thrown *applicationPanic
	evaluation := s.api.Evaluate(featurevisor.PackageEvaluationRequest{Type: string(EvaluationType), Key: schema, Context: context}, func(scope featurevisor.PackageEvaluationScope) (answer featurevisor.PackageAnswer, err error) {
		// A panic with nil is a panic too, which recover reports as nothing when GODEBUG has panicnil=1.
		completed := false
		defer func() {
			if completed {
				return
			}
			// The stack it was raised on, still below this function, for whoever logs the evaluation's error.
			failure := &applicationPanic{value: recover(), stack: debug.Stack()}
			if scope.Err() == nil {
				thrown = failure
			}
			err = failure
		}()
		answer = body(scope, matcherOf(scope))
		completed = true
		return answer, nil
	})
	if thrown != nil {
		panic(thrown.value)
	}
	return evaluation.Reason
}

// applicationPanic is a panic of the application's own code during a
// validation, as the schema's evaluation fails with it: the value, which the
// caller recovers as it was, and the stack it was raised on, which %+v prints
// after the message.
type applicationPanic struct {
	value any
	stack []byte
}

func (p *applicationPanic) Error() string {
	if p.value == nil {
		return "panic with nil"
	}
	return fmt.Sprint(p.value)
}

// Unwrap gives the error the application panicked with, if it was one.
func (p *applicationPanic) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

func (p *applicationPanic) Format(state fmt.State, verb rune) {
	if verb == 'v' && state.Flag('+') {
		fmt.Fprintf(state, "%s\n%s", p.Error(), p.stack)
		return
	}
	fmt.Fprint(state, p.Error())
}

// matcherOf answers a schema's conditions in a package evaluation, with input leaves reading the value at the node.
func matcherOf(scope featurevisor.PackageEvaluationScope) matcher {
	return func(conditions any, input featurevisor.ConditionReader) bool {
		return scope.MatchConditions(conditions, map[string]featurevisor.ConditionReader{"input": input})
	}
}

// contextVersion gives a number that changes when the instance's context or sticky values do, which a
// view's conditions read. It listens from the first call on, so an instance without a view never makes
// the SDK work out what changed.
func (s *store) contextVersion() uint64 {
	s.mu.Lock()
	if !s.watching {
		s.watching = true
		s.mu.Unlock()
		bump := func(featurevisor.EventDetails) {
			s.mu.Lock()
			s.contextChanges++
			s.mu.Unlock()
		}
		stops := []featurevisor.Unsubscribe{
			s.f.On(featurevisor.EventNameContextSet, bump),
			s.f.On(featurevisor.EventNameStickyFeaturesSet, bump),
			s.f.On(featurevisor.EventNameStickyVariablesSet, bump),
		}
		s.mu.Lock()
		s.watchStops = append(s.watchStops, stops...)
	}
	defer s.mu.Unlock()
	return s.contextChanges
}

// once reports whether an id is new for the datafile that is current, forgetting the ids of an earlier one.
func (s *store) once(id string) bool {
	revision := s.api.GetRevision()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revision != revision {
		s.revision = revision
		s.reported = map[string]bool{}
	}
	if s.reported[id] {
		return false
	}
	s.reported[id] = true
	return true
}

func (s *store) unsupportedPattern(pattern string) {
	if !s.once("pattern " + pattern) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level:   featurevisor.LogLevelError,
		Code:    "schema_pattern_unsupported",
		Message: "Pattern " + quote(pattern) + " does not compile in Go, so it fails every value.",
		Details: map[string]interface{}{"pattern": pattern},
	})
}

func (s *store) mutationFailed(schema string, err error) {
	if !s.once("mutation " + schema) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level:         featurevisor.LogLevelError,
		Code:          "schema_mutation_error",
		Message:       fmt.Sprintf("A mutation of schema %s cannot be applied, so the rules it changes fail every value.", quote(schema)),
		OriginalError: err,
		Details:       map[string]interface{}{"schemaKey": schema},
	})
}

// referenceTooDeep reports, once per datafile, a value nested more references deep than the limit.
func (s *store) referenceTooDeep(schema string) {
	if !s.once("depth " + schema) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level:   featurevisor.LogLevelError,
		Code:    "schema_reference_depth",
		Message: fmt.Sprintf("Schema %s fails the value closed, since the value is nested more than %d references deep.", quote(schema), maxReferenceDepth),
		Details: map[string]interface{}{"schemaKey": schema},
	})
}

// checkFailed reports, once per schema and check key and datafile, a check in code or an option
// source's lookup that panicked or returned an error, which fails the value it checks closed.
func (s *store) checkFailed(schema string, check string, path string, err error) {
	id, _ := json.Marshal([]string{"check", schema, check})
	if !s.once(string(id)) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level:         featurevisor.LogLevelError,
		Code:          "schema_check_error",
		Message:       fmt.Sprintf("Check %s of schema %s threw or rejected, so the value it checks fails closed.", quote(check), quote(schema)),
		OriginalError: err,
		Details:       map[string]interface{}{"schemaKey": schema, "check": check, "path": path},
	})
}

// reportMissing reports schema_not_found once per key and datafile.
func (s *store) reportMissing(key string) {
	if !s.once("missing " + key) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level:   featurevisor.LogLevelWarn,
		Code:    "schema_not_found",
		Message: "Schema \"" + key + "\" is not in the datafile. Check that a target delivers it.",
		Details: map[string]interface{}{"schemaKey": key},
	})
}

// stringItems are the items of an array without items, which are strings, as one node, so its validator is kept.
var stringItems = node{"type": "string"}

// location is a field inside a schema: its node, and the message path and messages around it.
type location struct {
	node   any
	mpath  []string
	scopes []scope
	// value is the field's value in a view's values.
	value any
	// required is whether the object the field sits in requires it, after that object's mutations in a view.
	required bool
}

type adjustFunc func(node any, value any) any

// walk is how a view walks: its values, from which step they apply, and what applies a node's matching mutations.
type walk struct {
	value  any
	from   int
	adjust adjustFunc
}

// locate follows a path from a node, through references, properties, array
// items and the values an open object allows. It stops at oneOf, and gives
// false for a path the schema does not describe. In a view, each node on the
// way, and each schema it references, has its matching mutations applied for
// the value there.
func locate(resolve resolver, root any, steps []step, mpathStart []string, scopesStart []scope, w *walk) (location, bool) {
	current := root
	var value any
	if w != nil {
		value = w.value
	}
	required := false
	mpath := append([]string{}, mpathStart...)
	scopes := append([]scope{}, scopesStart...)

	for index, s := range steps {
		inView := w != nil && index >= w.from
		var adjust adjustFunc
		if inView {
			adjust = w.adjust
		}
		required = false
		// The node's messages, then those of each schema it references, at the same depth.
		seen := map[string]bool{}
		resolved := current
		if adjust != nil {
			resolved = adjust(current, value)
		}
		var object node
		for {
			object = asMap(resolved)
			if object == nil {
				return location{}, false
			}
			if messages := asMap(object["messages"]); messages != nil {
				scopes = append(scopes, scope{messages: messages, base: len(mpath)})
			}
			key, isReference := asString(object["schema"])
			if !isReference {
				break
			}
			if seen[key] {
				return location{}, false
			}
			seen[key] = true
			target := resolve.node(key)
			resolved = target
			if adjust != nil {
				resolved = adjust(target, value)
			}
		}
		if _, isList := asList(object["oneOf"]); isList {
			return location{}, false
		}

		switch s.kind {
		case stepKey:
			properties := asMap(object["properties"])
			// A key required lists is required whatever properties holds.
			if list, ok := asList(object["required"]); ok {
				for _, key := range list {
					if key == s.key {
						required = true
					}
				}
			}
			if property, found := properties[s.key]; found {
				current = property
				mpath = append(mpath, s.key)
			} else if additional := asMap(object["additionalProperties"]); additional != nil {
				current = additional
				mpath = append(mpath, "*")
			} else {
				return location{}, false
			}
			if inView {
				value = asMap(value)[s.key]
			}
		case stepValues:
			additional := asMap(object["additionalProperties"])
			if additional == nil {
				return location{}, false
			}
			current = additional
			mpath = append(mpath, "*")
			// * names no one value.
			if inView {
				value = nil
			}
		default:
			// An index or []: every item of an array is described alike.
			if object["type"] != "array" {
				return location{}, false
			}
			if items, found := object["items"]; found {
				current = items
			} else {
				current = stringItems
			}
			mpath = append(mpath, "[]")
			if inView {
				list, _ := asList(value)
				if s.kind == stepIndex && s.index < len(list) {
					value = list[s.index]
				} else {
					value = nil
				}
			}
		}
	}
	return location{node: current, mpath: mpath, scopes: scopes, value: value, required: required}, true
}
