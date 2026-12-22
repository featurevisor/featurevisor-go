// Package schemas validates data against the schemas a Featurevisor datafile
// carries, with the same rules, messages and conditions as @featurevisor/schemas
// in JavaScript.
//
//	s := schemas.New(f)
//	result := s.Validate("signUp", request)
//	if !result.Valid() {
//		return result.Flattened()
//	}
package schemas

import (
	"sync"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// Schemas validates against the schemas of a Featurevisor instance's datafile.
// It holds no copy of them: every handle reads the current datafile when it is
// used, so a new datafile takes effect at the next validation.
type Schemas struct {
	store   *store
	options Options

	mu        sync.Mutex
	handles   map[string]*Handle
	listeners map[int]featurevisor.Unsubscribe
	nextID    int
}

// New gives Schemas for the instance CreateFeaturevisor returns. Pass a child's context to validate instead of a child.
func New(f *featurevisor.Featurevisor, options ...Options) *Schemas {
	s := &Schemas{store: newStore(f), handles: map[string]*Handle{}, listeners: map[int]featurevisor.Unsubscribe{}}
	if len(options) > 0 {
		s.options = options[0]
	}
	return s
}

// Get gives a schema's handle, the same one for the same key, or one with a form's messages, refinements and option sources.
func (s *Schemas) Get(key string, options ...HandleOptions) *Handle {
	if len(options) > 0 {
		handleOptions := options[0]
		return newHandle(s, key, &handleOptions, nil, nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if handle, found := s.handles[key]; found {
		return handle
	}
	handle := newHandle(s, key, nil, nil, nil)
	// Only for a key the datafile has, so asking for keys it lacks keeps nothing.
	if s.store.entry(key) != nil {
		s.handles[key] = handle
	}
	return handle
}

// Validate validates a value against a schema.
func (s *Schemas) Validate(key string, value any, options ...ValidateOptions) Result {
	return s.Get(key).Validate(value, options...)
}

// IsValid reports whether a value passes a schema.
func (s *Schemas) IsValid(key string, value any, options ...ValidateOptions) bool {
	return s.Get(key).IsValid(value, options...)
}

// Parse returns the value, or a *Error with the issues found.
func (s *Schemas) Parse(key string, value any, options ...ValidateOptions) (any, error) {
	return s.Get(key).Parse(value, options...)
}

// Keys gives the keys of the schemas the datafile carries, sorted.
func (s *Schemas) Keys() []string { return s.store.keys() }

// Has reports whether the datafile carries a schema.
func (s *Schemas) Has(key string) bool { return s.store.entry(key) != nil }

// listen calls back on every datafile the Featurevisor instance accepts, until closed.
func (s *Schemas) listen(callback func()) featurevisor.Unsubscribe {
	// Every datafile, and every change of the context or the sticky values, which a version can follow.
	stops := []featurevisor.Unsubscribe{}
	for _, name := range []featurevisor.EventName{featurevisor.EventNameDatafileSet, featurevisor.EventNameContextSet, featurevisor.EventNameStickyFeaturesSet, featurevisor.EventNameStickyVariablesSet} {
		stops = append(stops, s.store.f.On(name, func(featurevisor.EventDetails) { callback() }))
	}
	stop := func() {
		for _, each := range stops {
			each()
		}
	}
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	s.listeners[id] = stop
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		current, found := s.listeners[id]
		delete(s.listeners, id)
		s.mu.Unlock()
		if found {
			current()
		}
	}
}

// Close stops every subscription and removes the module from the Featurevisor instance.
func (s *Schemas) Close() {
	s.mu.Lock()
	stops := make([]featurevisor.Unsubscribe, 0, len(s.listeners))
	for _, stop := range s.listeners {
		stops = append(stops, stop)
	}
	s.listeners = map[int]featurevisor.Unsubscribe{}
	s.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	s.store.close()
}
