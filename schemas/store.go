package schemas

import (
	"fmt"
	"reflect"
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

	mu       sync.Mutex
	compiled map[string]compiledSchema
	reported map[string]bool
}

type compiledSchema struct {
	// entry is kept so the map it is compared by identity with stays alive.
	entry    node
	validate validator
}

func newStore(f *featurevisor.Featurevisor) *store {
	if f == nil {
		panic("schemas need a Featurevisor instance")
	}
	s := &store{f: f, compiled: map[string]compiledSchema{}, reported: map[string]bool{}}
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
	if api == nil || api.GetEntry == nil || api.Evaluate == nil {
		s.close()
		panic("schemas need a featurevisor-go whose modules can read datafile sections")
	}
	s.api = *api
	return s
}

func (s *store) close() {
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

func sameMap(first map[string]any, second map[string]any) bool {
	return reflect.ValueOf(first).Pointer() == reflect.ValueOf(second).Pointer()
}

// node gives a schema's node, without compiling it.
func (s *store) node(key string) node {
	return s.entry(key)
}

// resolve gives the schema's node and validator, compiled once per entry. Compiling reads only the
// nodes of the schemas it references, so a schema that references itself compiles.
func (s *store) resolve(key string) (node, validator, bool) {
	object := s.entry(key)
	if object == nil {
		return nil, nil, false
	}
	s.mu.Lock()
	cached, found := s.compiled[key]
	s.mu.Unlock()
	if found && sameMap(cached.entry, object) {
		return object, cached.validate, true
	}
	validate := compileNode(object, s)
	s.mu.Lock()
	s.compiled[key] = compiledSchema{entry: object, validate: validate}
	s.mu.Unlock()
	return object, validate, true
}

// evaluate runs the body in the schema's package evaluation, so modules see it as
// they see a getter, and its conditions read the context they leave. Conditions
// read through the SDK, so a segment means in a schema what it means in a flag.
func (s *store) evaluate(schema string, context featurevisor.Context, body func(context featurevisor.Context, match matcher)) {
	s.api.Evaluate(featurevisor.PackageEvaluationRequest{Type: "schema", Key: schema, Context: context}, func(scope featurevisor.PackageEvaluationScope) {
		body(scope.Context, func(conditions any, input featurevisor.ConditionReader) bool {
			return scope.MatchConditions(conditions, map[string]featurevisor.ConditionReader{"input": input})
		})
	})
}

func (s *store) once(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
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

// referenceTooDeep reports, once, a schema that follows references deeper than any value can need.
func (s *store) referenceTooDeep(schema string) {
	if !s.once("depth " + schema) {
		return
	}
	s.api.ReportDiagnostic(featurevisor.FeaturevisorDiagnostic{
		Level: featurevisor.LogLevelError,
		Code:  "schema_reference_depth",
		Message: fmt.Sprintf("Schema %s follows references more than %d deep, so it fails the value. "+
			"A schema that references itself must read deeper into the value each time.", quote(schema), maxReferenceDepth),
		Details: map[string]interface{}{"schemaKey": schema},
	})
}

// reportMissing reports schema_not_found once per key.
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
		var adjust adjustFunc
		if w != nil && index >= w.from {
			adjust = w.adjust
		}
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
		inView := w != nil && index >= w.from

		switch s.kind {
		case stepKey:
			properties := asMap(object["properties"])
			required = false
			if property, found := properties[s.key]; found {
				current = property
				mpath = append(mpath, s.key)
				if list, ok := asList(object["required"]); ok {
					for _, key := range list {
						if key == s.key {
							required = true
						}
					}
				}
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
			required = false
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
			required = false
			if object["type"] != "array" {
				return location{}, false
			}
			if items, found := object["items"]; found {
				current = items
			} else {
				current = map[string]any{"type": "string"}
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
