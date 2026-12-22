package schemas

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"unicode/utf16"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const section = "schemas"
const moduleName = "@featurevisor/schemas"

// named holds the addresses of Featurevisor instances whose schemas module holds
// the package's name, which only one module on an instance can. Addresses, not
// instances, so an instance nobody closes is still collected. A new instance at
// a reused address only registers without the name.
var named sync.Map

// memo keeps what was made for a key, in two generations: a new datafile makes the current map the
// previous one, and a hit there moves back, so what a datafile leaves alone survives it, and what two
// datafiles leave unused goes. Go has no weak maps to let go of the nodes of a datafile nobody holds,
// and an entry keeps the node its address names, so that address stays its own. A store's lock guards it.
type memo[K comparable, V any] struct {
	current  map[K]V
	previous map[K]V
}

func (m *memo[K, V]) get(key K) (V, bool) {
	if value, found := m.current[key]; found {
		return value, true
	}
	value, found := m.previous[key]
	if found {
		m.put(key, value)
	}
	return value, found
}

// maxMemo is how many entries a generation of a memo holds before it starts the next, since the rules
// mutations make are new nodes, which values choose.
const maxMemo = 8192

func (m *memo[K, V]) put(key K, value V) {
	if len(m.current) >= maxMemo {
		m.rotate()
	}
	if m.current == nil {
		m.current = map[K]V{}
	}
	m.current[key] = value
}

func (m *memo[K, V]) rotate() {
	m.previous, m.current = m.current, nil
}

// nodeMemo keeps a value for each node object, by the node's identity.
type nodeMemo[V any] struct{ memo[uintptr, V] }

// mutatedNode is a node's rules under the mutations an id names, or why they cannot be had.
type mutatedNode struct {
	rules node
	err   error
}

// nodeRules keeps a node's rules for the ids of matching mutations.
type nodeRules struct {
	source node
	byID   map[string]mutatedNode
}

// useNode is the schema a reference with overrides leads to, as the reference has it.
type useNode struct {
	reference node
	target    node
	node      node
}

// unknownConditions is what a node's conditions hold that the SDK does not know, with the node its address names.
type unknownConditions struct {
	node  node
	found string
}

// schemaReaders are the readers a schema's conditions take, whose names say which leaves the SDK knows.
var schemaReaders = map[string]featurevisor.ConditionReader{"input": func(string) (any, bool) { return nil, false }}

// unsupported gives the first construct in a node's mutations' and issues entries' conditions that the SDK
// does not know, or empty. Such conditions would not match, so a rule that tightens what the node accepts
// would let through what it refuses: the node fails closed instead. An SDK that cannot say leaves them be.
func (s *store) unsupported(object node) string {
	if s.api.FindUnsupportedCondition == nil {
		return ""
	}
	address := identity(object)
	s.mu.Lock()
	cached, found := s.unknownConditions.get(address)
	s.mu.Unlock()
	if found {
		return cached.found
	}
	construct := ""
	for _, name := range []string{"mutations", "issues"} {
		list, _ := asList(object[name])
		for _, item := range list {
			if entry := asMap(item); entry != nil && construct == "" {
				construct = s.api.FindUnsupportedCondition(entry["conditions"], schemaReaders)
			}
		}
	}
	s.mu.Lock()
	s.unknownConditions.put(address, unknownConditions{node: object, found: construct})
	s.mu.Unlock()
	return construct
}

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
	// compiled holds each node's validator, for every handle of the instance.
	compiled nodeMemo[compiledNode]
	// mutated holds a node's rules under the mutations an id names, so a view's nodes are the same maps
	// from one call to the next, and their validators are found again.
	mutated nodeMemo[*nodeRules]
	// unknownConditions holds each node's unsupported conditions, found once.
	unknownConditions nodeMemo[unknownConditions]
	// uses holds what each reference with overrides leads to, and known what each oneOf's branches came to.
	uses  nodeMemo[useNode]
	known nodeMemo[*knownVariants]
	// numbered and seen are the schemas' edition and the SDK's count they were last compared at, and
	// entries are what they were then, held so no address is given to another schema meanwhile.
	editionMu sync.RWMutex
	entries   map[string]node
	numbered  uint64
	seen      uint64
	// facts are what each schema's rules say of it, worked out once per datafile, and read on every validation.
	factsMu sync.RWMutex
	facts   map[string]*schemaFacts
	// outside and fingerprints are what each schema reads from outside its value, and the version it last made of it.
	outside      map[string]outsideEntry
	fingerprints map[string]fingerprint
	// reported and revision hold what was said for the datafile of revision, dropped for a new one.
	reported map[string]bool
	// datafiles counts the datafiles set, which moves even when one keeps the revision of the last.
	datafiles  atomic.Uint64
	generation uint64
}

type compiledNode struct {
	node     node
	validate validator
	// valid is what a valid validation answers modules, for a schema's root, which
	// has a hash: built once and shared by every valid validation of the entry.
	valid any
}

func newStore(f *featurevisor.Featurevisor) *store {
	if f == nil {
		panic("schemas need a Featurevisor instance")
	}
	s := &store{f: f, reported: map[string]bool{}, facts: map[string]*schemaFacts{}, outside: map[string]outsideEntry{}, fingerprints: map[string]fingerprint{}}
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
	// A validation is an Evaluate, through every module phase, and a description only a Read.
	if api.Read == nil || api.Evaluate == nil || api.GetGeneration == nil {
		s.close()
		panic("schemas need a featurevisor-go whose modules answer package evaluations, the release published with this one or later")
	}
	s.api = *api
	s.forget = f.On(featurevisor.EventNameDatafileSet, func(featurevisor.EventDetails) {
		s.mu.Lock()
		s.compiled.rotate()
		s.mutated.rotate()
		s.uses.rotate()
		s.unknownConditions.rotate()
		s.known.rotate()
		s.mu.Unlock()
		// Last, so whoever sees the new count sees the caches already dropped.
		s.datafiles.Add(1)
	})
	return s
}

func (s *store) close() {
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
	cached, found := s.compiled.get(address)
	s.mu.Unlock()
	if found {
		return cached
	}
	compiled := compiledNode{node: object, validate: compileNode(object, s)}
	if hash, isText := object["hash"].(string); isText {
		compiled.valid = EvaluationDetails{Valid: true, Hash: hash, Issues: noIssues}
	}
	s.mu.Lock()
	s.compiled.put(address, compiled)
	s.mu.Unlock()
	return compiled
}

// rules gives a node's rules with the mutations an id names applied, the same map for the same node and
// id while the node keeps it, which it does for at most maxCombinations.
func (s *store) rules(object node, id string) (node, error) {
	address := identity(object)
	s.mu.Lock()
	var cached mutatedNode
	kept, found := s.mutated.get(address)
	if found {
		cached, found = kept.byID[id]
	}
	s.mu.Unlock()
	if found {
		return cached.rules, cached.err
	}
	rules, err := mutatedRules(object, id)
	s.mu.Lock()
	kept, found = s.mutated.get(address)
	if !found || len(kept.byID) >= maxCombinations {
		kept = &nodeRules{source: object, byID: map[string]mutatedNode{}}
		s.mutated.put(address, kept)
	}
	kept.byID[id] = mutatedNode{rules: rules, err: err}
	s.mu.Unlock()
	return rules, err
}

// use gives the schema a reference with overrides leads to, made once while it leads to the same schema.
func (s *store) use(reference node, target node, build func() node) node {
	address := identity(reference)
	s.mu.Lock()
	cached, found := s.uses.get(address)
	s.mu.Unlock()
	if found && identity(cached.target) == identity(target) {
		return cached.node
	}
	made := useNode{reference: reference, target: target, node: build()}
	s.mu.Lock()
	s.uses.put(address, made)
	s.mu.Unlock()
	return made.node
}

// variants gives what a oneOf's branches came to, made again once a branch leads to another schema.
func (s *store) variants(object node, valid func(*knownVariants) bool, build func() *knownVariants) *knownVariants {
	address := identity(object)
	s.mu.Lock()
	cached, found := s.known.get(address)
	s.mu.Unlock()
	if found && valid(cached) {
		return cached
	}
	made := build()
	s.mu.Lock()
	s.known.put(address, made)
	s.mu.Unlock()
	return made
}

// pattern gives a pattern compiled once, or nil when it does not compile.
func (s *store) pattern(source string) *regexp.Regexp { return compilePattern(source) }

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
func (s *store) read(schema string, context featurevisor.Context, body func(given access)) {
	s.api.Read(featurevisor.PackageEvaluationRequest{Type: string(EvaluationType), Key: schema, Context: context}, func(scope featurevisor.PackageEvaluationScope) {
		body(accessOf(scope))
	})
}

// access is what a schema's package evaluation gives: the context its modules leave, a matcher for its
// conditions and a reader for what keywords read, all answering in the evaluation's one session.
type access struct {
	context featurevisor.Context
	match   matcher
	scope   featurevisor.PackageEvaluationScope
}

// matcher answers conditions in the evaluation's session, made when the first condition is asked.
func (a access) matcher() matcher {
	if a.match == nil {
		return matcherOf(a.scope)
	}
	return a.match
}

func accessOf(scope featurevisor.PackageEvaluationScope) access {
	return access{context: scope.Context, scope: scope}
}

// evaluate runs the body in the schema's evaluation, through every module phase, as read does and then
// AfterEvaluation and ObserveEvaluation, so modules see the validation. The body answers the reason and
// details, and the reason modules leave is returned. A condition that fails, such as one reading a
// dependency cycle, makes the answer error, and the scope's Err tells the body so, which stops wording
// issues then. A panic of the application's own code in the body, such as a translator's, fails the
// evaluation and reaches the caller once modules have seen it fail, unless a condition had already failed it.
func (s *store) evaluate(schema string, context featurevisor.Context, body func(given access) featurevisor.PackageAnswer) featurevisor.EvaluationReason {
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
		answer = body(accessOf(scope))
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

// changes gives the SDK's count of what evaluations read: the datafile, the context, sticky values
// and modules. It moves before any listener hears of a change, so what is kept under it is never
// older than what a listener sees. Read it before what is kept, never after.
func (s *store) changes() uint64 { return s.api.GetGeneration() }

// maxReported is how many reports are remembered as made, before they start again.
const maxReported = 1024

// once reports whether an id is new for the datafile that is current, forgetting the ids of an earlier one.
func (s *store) once(id string) bool {
	generation := s.datafiles.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation {
		s.generation = generation
		s.reported = map[string]bool{}
	}
	if s.reported[id] {
		return false
	}
	// Keys a request names can be anything, so what is remembered is bounded, and told again past it.
	if len(s.reported) >= maxReported {
		s.reported = map[string]bool{}
	}
	s.reported[id] = true
	return true
}

// fail says once per datafile why a schema fails values closed, as an error diagnostic. A limit left out
// by ifMissing is the exception: every validation that runs without one says so at debug, for
// telemetry that counts them.
func (s *store) fail(failed failure) {
	name := quote(failed.schema)
	if failed.code == "schema_read_skipped" {
		s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
			Level:   featurevisor.LogLevelDebug,
			Code:    failed.code,
			Message: fmt.Sprintf("Schema %s validated without %s, since %s has no value.", name, failed.keyword, failed.read),
			Details: map[string]any{"schemaKey": failed.schema, "keyword": failed.keyword, "read": failed.read},
		})
		return
	}
	// A pattern fails alike in every schema, so it is reported once whichever carries it.
	id, _ := json.Marshal([]string{failed.code, failed.schema, failed.pattern, failed.check, failed.keyword, failed.format, failed.read, failed.construct})
	if !s.once(string(id)) {
		return
	}
	diagnostic := featurevisor.FeaturevisorDiagnostic{Level: featurevisor.LogLevelError, Code: failed.code, OriginalError: failed.err}
	switch failed.code {
	case "schema_pattern_unsupported":
		diagnostic.Message = "Pattern " + quote(failed.pattern) + " does not compile in Go, so it fails every value."
		diagnostic.Details = map[string]any{"pattern": failed.pattern}
	case "schema_mutation_error":
		diagnostic.Message = fmt.Sprintf("A mutation of schema %s cannot be applied, so the rules it changes fail every value.", name)
		diagnostic.Details = map[string]any{"schemaKey": failed.schema}
	case "schema_check_error":
		diagnostic.Message = fmt.Sprintf("Check %s of schema %s threw or rejected, so the value it checks fails closed.", quote(failed.check), name)
		diagnostic.Details = map[string]any{"schemaKey": failed.schema, "check": failed.check, "path": failed.path}
	case "schema_keyword_unsupported":
		if failed.construct != "" {
			diagnostic.Message = fmt.Sprintf("Schema %s has conditions with %s, which this release of the SDK does not read, so the values they apply to fail closed rather than pass a rule that would refuse them. Upgrade the SDK, or keep the conditions out of what this application's target delivers.", name, failed.construct)
			diagnostic.Details = map[string]any{"schemaKey": failed.schema, "keyword": "conditions", "construct": failed.construct}
			break
		}
		what := "keyword " + quote(failed.keyword)
		details := map[string]any{"schemaKey": failed.schema, "keyword": failed.keyword}
		if failed.format != "" {
			what = "format " + quote(failed.format)
			details["format"] = failed.format
		}
		diagnostic.Message = fmt.Sprintf("Schema %s uses %s, which this release of the schemas package does not read, so the values it applies to fail closed. Upgrade the package, or keep the keyword out of what this application's target delivers.", name, what)
		diagnostic.Details = details
	case "schema_read_missing":
		diagnostic.Message = fmt.Sprintf("Keyword %s of schema %s reads %s, which has no value, so the values it applies to fail closed. Give it one, or say what the keyword does without it with ifMissing.", failed.keyword, name, failed.read)
		diagnostic.Details = map[string]any{"schemaKey": failed.schema, "keyword": failed.keyword, "read": failed.read}
	case "schema_read_invalid":
		diagnostic.Message = fmt.Sprintf("Keyword %s of schema %s reads %s, whose value it cannot use, so the values it applies to fail closed.", failed.keyword, name, failed.read)
		diagnostic.Details = map[string]any{"schemaKey": failed.schema, "keyword": failed.keyword, "read": failed.read}
	default:
		diagnostic.Message = fmt.Sprintf("Schema %s fails the value closed, since its references nest more than %d deep in the value, or come back to it at the same value.", name, maxReferenceDepth)
		diagnostic.Details = map[string]any{"schemaKey": failed.schema}
	}
	s.api.ReportDiagnostic(diagnostic)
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
		Details: map[string]any{"schemaKey": key},
	})
}

// schemaFacts are what a schema's rules say of it, each worked out once per datafile and read without a lock.
type schemaFacts struct {
	// made is the edition the facts were worked out at.
	made                                                               uint64
	values, input, always, context, mutations, contextMutates, entries fact
}

// fact is one answer: unknown, or no or yes.
type fact struct{ state atomic.Int32 }

func (f *fact) get(work func() bool) bool {
	if state := f.state.Load(); state != 0 {
		return state == 2
	}
	found := work()
	if found {
		f.state.Store(2)
	} else {
		f.state.Store(1)
	}
	return found
}

// edition gives a number that changes when any schema does, whatever revision the datafile keeps, so
// what rests on the schemas is kept while only the context or sticky values change. It is read before
// what is kept, never after.
func (s *store) edition() uint64 {
	changes := s.changes()
	s.editionMu.RLock()
	seen, numbered := s.seen, s.numbered
	s.editionMu.RUnlock()
	if seen == changes {
		return numbered
	}
	// Read outside the lock, after the count, so they are never older than it says.
	keys := s.keys()
	entries := make(map[string]node, len(keys))
	for _, key := range keys {
		entries[key] = s.entry(key)
	}
	s.editionMu.Lock()
	defer s.editionMu.Unlock()
	// Another goroutine may have compared at a later count, whose schemas these must not replace.
	if s.seen < changes {
		if !maps.EqualFunc(s.entries, entries, func(first node, second node) bool { return identity(first) == identity(second) }) {
			s.numbered++
			s.entries = entries
		}
		s.seen = changes
	}
	return s.numbered
}

// factsOf gives what a schema's rules say of it, made again once a schema changes.
func (s *store) factsOf(key string) *schemaFacts {
	made := s.edition()
	s.factsMu.RLock()
	facts := s.facts[key]
	s.factsMu.RUnlock()
	if facts != nil && facts.made == made {
		return facts
	}
	s.factsMu.Lock()
	defer s.factsMu.Unlock()
	if facts = s.facts[key]; facts == nil || facts.made != made {
		facts = &schemaFacts{made: made}
		// A key the datafile lacks keeps nothing, so keys a request names cost no memory.
		if s.entry(key) != nil {
			s.facts[key] = facts
		}
	}
	return facts
}

// readsValues reports whether a schema's keywords read values, at any node and through references, so its description follows the context.
func (s *store) readsValues(key string) bool {
	return s.factsOf(key).values.get(func() bool { return readsValues(s.entry(key), s) })
}

// readsInput reports whether a schema can read a value otherwise than as given: an excluded field, a blank one or trimmed text.
func (s *store) readsInput(key string) bool {
	return s.factsOf(key).input.get(func() bool { return readsInput(s.entry(key), s) })
}

// readsFormAgain reports whether a schema has mutations or variants at any depth, so how its form data reads depends on what was read.
func (s *store) readsFormAgain(key string) bool {
	return s.factsOf(key).mutations.get(func() bool {
		return someNode(s.entry(key), s, func(each node) bool { return hasMutations(each) || variantsOf(each, s) != nil })
	})
}

// holdsEntries reports whether a schema has issues entries, which a view's field judges on the whole input.
func (s *store) holdsEntries(key string) bool {
	return s.factsOf(key).entries.get(func() bool { return holdsEntries(s.entry(key), s) })
}

// contextMutates reports whether a schema has mutations whose conditions read the context alone, which a handle outside a view applies.
func (s *store) contextMutates(key string) bool {
	return s.factsOf(key).contextMutates.get(func() bool { return contextMutates(s.entry(key), s) })
}

// alwaysChanges reports whether a schema has mutations that always apply, which a handle outside a view describes it with.
func (s *store) alwaysChanges(key string) bool {
	return s.factsOf(key).always.get(func() bool { return alwaysChanges(s.entry(key), s) })
}

// followsContext reports whether what a schema says or accepts follows the context, through what its rules read.
func (s *store) followsContext(key string) bool {
	return s.factsOf(key).context.get(func() bool { return followsContext(s.entry(key), s) })
}

// contextualVersion is version, and with the context for a schema whose rules read it, for what renders with the schema.
func (s *store) contextualVersion(key string, context featurevisor.Context) any {
	version := s.version(key)
	text, isText := version.(string)
	if !isText || !s.followsContext(key) {
		return version
	}
	// Worked out again only once the context, a sticky value or the datafile has changed.
	stamp := strconv.FormatUint(s.changes(), 10) + " " + textOf(map[string]any(context))
	s.mu.Lock()
	kept, found := s.fingerprints[key]
	s.mu.Unlock()
	if found && kept.version == text && kept.stamp == stamp {
		return kept.made
	}
	// Read before the schema, so an older one is never kept as a newer count's.
	at := s.edition()
	s.mu.Lock()
	known, found := s.outside[key]
	s.mu.Unlock()
	if !found || known.at != at {
		known = outsideEntry{at: at, reads: outsideReadsOf(s.entry(key), s)}
		s.mu.Lock()
		if len(s.outside) >= maxReported {
			s.outside = map[string]outsideEntry{}
		}
		s.outside[key] = known
		s.mu.Unlock()
	}
	answers := []any{}
	s.read(key, context, func(given access) {
		for _, conditions := range known.reads.conditions {
			answers = append(answers, s.answerOutside(func() any { return given.matcher()(conditions, noInput) }))
		}
		for _, source := range known.reads.sources {
			answers = append(answers, s.answerOutside(func() any {
				value, present := given.scope.Read(source)
				return []any{present, value}
			}))
		}
	})
	made := text + " " + digest(textOf(answers))
	s.mu.Lock()
	if len(s.fingerprints) >= maxReported {
		s.fingerprints = map[string]fingerprint{}
	}
	s.fingerprints[key] = fingerprint{version: text, stamp: stamp, made: made}
	s.mu.Unlock()
	return made
}

// outsideEntry is what a schema reads from outside its value, its referenced schemas included, kept until a schema changes.
type outsideEntry struct {
	at    uint64
	reads outsideReads
}

// fingerprint is the version a schema last made, with what it was made at.
type fingerprint struct{ version, stamp, made string }

// noInput reads nothing, for answering a schema's conditions without a value.
func noInput(string) (any, bool) { return nil, false }

// answerOutside gives what work answers, or "error" for a read that fails.
func (s *store) answerOutside(work func() any) (answer any) {
	defer func() {
		if recover() != nil {
			answer = "error"
		}
	}()
	return work()
}

// digest is a short digest of text, FNV-1a in base 36, so a version holds what was read without showing it.
func digest(text string) string {
	hash := uint32(0x811c9dc5)
	for _, unit := range utf16.Encode([]rune(text)) {
		hash ^= uint32(unit)
		hash *= 0x01000193
	}
	return strconv.FormatUint(uint64(hash), 36)
}

// stringItems are the items of an array without items, which are strings, as one node, so its validator is kept.
var stringItems = node{"type": "string"}

// location is a field inside a schema: its node, and the message path and messages around it.
type location struct {
	node   any
	mpath  []string
	scopes []scope
	// value is the field's value in a view's values, or absent where there is none.
	value any
	// required is whether the object the field sits in requires it, after that object's mutations in a view.
	required bool
	// dependentOn is the key beside the field, in a view's values, that brings it along through dependentRequired.
	dependentOn string
	// around is the object the field sits in, in a view's values.
	around any
	// excluded is whether the field, or one it sits in, is excluded.
	excluded bool
	// readOnly is whether an object the field sits in is read only, which makes the field read only too.
	readOnly bool
	// open is whether the path names no one value, outside a view or past [] or *, so any variant can be there.
	open bool
}

type adjustFunc func(node any, value any) any

// walk is how a view walks: its values, from which step they apply, and what applies a node's matching mutations.
type walk struct {
	value  any
	from   int
	adjust adjustFunc
	// open is whether it has no values, and only applies the mutations that always do.
	open bool
}

// hasField reports whether an object lists a field.
func hasField(object node, key string) bool {
	_, found := asMap(object["properties"])[key]
	return found
}

// anyValue is the node of an open object's values where it allows any value, additionalProperties true, which no rule judges.
var anyValue = node{}

// valuesNode gives the node of an open object's values: its additionalProperties schema, or any value
// where it is true, though not in variants no value has chosen, whose true only says nobody can tell
// an extra key yet.
func valuesNode(object node) node {
	if additional := asMap(object["additionalProperties"]); additional != nil {
		return additional
	}
	if object["additionalProperties"] == true && !isUnchosen(object) {
		return anyValue
	}
	return nil
}

// withOpenKeys gives a path's steps with * for each key an open object does not list, as the paths
// of what rules read name one. A path the schema does not describe is as it was.
func withOpenKeys(steps []step, root any, resolve resolver) []step {
	found, ok := locate(resolve, root, steps, lookup{}, nil)
	if !ok {
		return steps
	}
	general := append([]step{}, steps...)
	for at, each := range steps {
		if found.mpath[at] == "*" && each.kind == stepKey && each.key != "*" {
			general[at] = step{kind: stepValues}
		}
	}
	return general
}

// locate follows a path from a node, through references, properties, array items and the values an
// open object allows. It stops at oneOf, and gives false for a path the schema does not describe. In a
// view, each node on the way, and each schema it references, has its matching mutations applied for
// the value there.
func locate(resolve resolver, root any, steps []step, start lookup, w *walk) (location, bool) {
	current := root
	var value any = absent
	if w != nil {
		value = w.value
	}
	required := false
	dependentOn := ""
	var around any
	excluded := false
	readOnly := false
	open := w == nil || w.open
	mpath := append([]string{}, start.mpath...)
	scopes := append([]scope{}, start.scopes...)

	for index, s := range steps {
		inView := w != nil && index >= w.from
		var adjust adjustFunc
		if inView {
			adjust = w.adjust
		}
		required = false
		dependentOn = ""
		// The node's messages, then those of each schema it references, at the same depth.
		seen := map[string]bool{}
		resolved := current
		if adjust != nil {
			resolved = adjust(current, value)
		}
		// An object that is read only makes every field inside it read only, as excluded reaches them.
		readOnly = readOnly || child(annotationsOf(current, resolve, nil), "readOnly") == true || child(child(resolved, "annotations"), "readOnly") == true
		var object node
		for turns := 0; ; turns++ {
			object = asMap(resolved)
			if object == nil || turns > 4*maxReferenceDepth {
				return location{}, false
			}
			if messages := asMap(object["messages"]); messages != nil {
				scopes = append(scopes, scope{messages: messages, base: len(mpath)})
			}
			key, isReference := asString(object["schema"])
			var variant node
			if !isReference {
				variant = variantFor(object, value, resolve)
			}
			if variant != nil && s.kind == stepKey && !hasField(variant, s.key) {
				if other := variantWith(object, s.key, resolve); other != nil && hasField(other, s.key) {
					variant = other
					// In a view, a field of a variant the value does not say it is does not apply.
					excluded = excluded || (inView && !open)
				}
			}
			// An object that can be null has the fields of its other branch.
			var inner any
			if variant != nil {
				inner = variant
			} else if !isReference {
				if branch := nullableOf(object, resolve); branch != nil {
					inner = branch
				}
			}
			if inner != nil {
				resolved = inner
				if adjust != nil {
					resolved = adjust(inner, value)
				}
				continue
			}
			if _, isOneOf := asList(object["oneOf"]); isOneOf {
				return location{}, false
			}
			if !isReference {
				break
			}
			if seen[key] {
				return location{}, false
			}
			seen[key] = true
			target := referenceOf(object, resolve)
			if target == nil {
				return location{}, false
			}
			resolved = target
			if adjust != nil {
				resolved = adjust(target, value)
			}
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
			if !required && asMap(object["dependentRequired"]) != nil {
				for _, need := range requiredKeys(object, value) {
					if need.key == s.key {
						required = true
						if need.brought {
							dependentOn = need.dependent
						}
					}
				}
			}
			if property, found := properties[s.key]; found {
				current = property
				// A view that starts at a field has no input for what is around it, so only what is inside
				// it can say the field does not apply, and it is judged rather than let through.
				excluded = excluded || (isExcluded(property) && (w == nil || index >= w.from))
				mpath = append(mpath, s.key)
			} else if values := valuesNode(object); values != nil {
				current = values
				mpath = append(mpath, "*")
			} else {
				return location{}, false
			}
			if inView {
				around = value
				value = fieldOf(value, s.key)
			}
		case stepValues:
			values := valuesNode(object)
			if values == nil {
				return location{}, false
			}
			current = values
			mpath = append(mpath, "*")
			// * names no one value.
			open = true
			if inView {
				around = value
				value = absent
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
			open = open || s.kind == stepItems
			if inView {
				list, _ := asList(value)
				if s.kind == stepIndex && s.index < len(list) {
					value = list[s.index]
				} else {
					value = absent
				}
			}
		}
	}
	return location{node: current, mpath: mpath, scopes: scopes, value: value, required: required, dependentOn: dependentOn, around: around, excluded: excluded, readOnly: readOnly, open: open}, true
}
