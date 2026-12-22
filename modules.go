package featurevisor

import (
	"sync"
	"sync/atomic"
)

// ConfigureBucketKeyOptions contains options for configuring bucket key
type ConfigureBucketKeyOptions struct {
	FeatureKey FeatureKey `json:"featureKey"`
	Context    Context    `json:"context"`
	BucketBy   BucketBy   `json:"bucketBy"`
	BucketKey  string     `json:"bucketKey"` // the initial bucket key, which can be modified by modules
}

// ConfigureBucketKey is a function type for configuring bucket key
type ConfigureBucketKey func(options ConfigureBucketKeyOptions) BucketKey

// ConfigureBucketValueOptions contains options for configuring bucket value
type ConfigureBucketValueOptions struct {
	FeatureKey  FeatureKey `json:"featureKey"`
	BucketKey   string     `json:"bucketKey"`
	Context     Context    `json:"context"`
	BucketValue int        `json:"bucketValue"` // the initial bucket value, which can be modified by modules
}

// ConfigureBucketValue is a function type for configuring bucket value
type ConfigureBucketValue func(options ConfigureBucketValueOptions) BucketValue

// FeaturevisorModuleApi is passed to modules during setup.
type FeaturevisorModuleApi struct {
	GetRevision func() string
	// GetGeneration gives a number that grows whenever what evaluations read can
	// have changed: the datafile, the context, sticky values or the modules. It
	// grows before any listener hears of the change, so what a package keeps under
	// it is never older than what a listener sees, whichever of the two came first.
	GetGeneration    func() uint64
	OnDiagnostic     func(handler FeaturevisorDiagnosticHandler, options ...FeaturevisorModuleDiagnosticOptions) FeaturevisorUnsubscribe
	ReportDiagnostic func(diagnostic FeaturevisorModuleReportedDiagnostic)
	// GetEntry returns an entry of a datafile section, such as
	// GetEntry("schemas", "signUp"), as stored and never copied, so treat it as
	// read only. A section is any top level datafile key besides the SDK's own
	// whose value is an object.
	GetEntry func(section string, key string) (interface{}, bool)
	// GetEntryKeys returns the keys of a datafile section's entries, empty for a missing section.
	GetEntryKeys func(section string) []string
	// MatchConditions answers conditions as Core writes them in datafiles, for a
	// package's own entries, with the instance's engine: segments, attributes,
	// and feature and variable leaves, which read through the getters in one
	// dependency session, with sticky values and modules. Readers answer leaves
	// only the package knows, such as "input", and "valueFrom" naming a reader
	// compares two reads. "value" is always a value, never read. The context is
	// merged over the instance's. Conditions can be JSON text. A condition that
	// cannot be answered, such as a dependency cycle, reports evaluation_error and
	// does not match.
	MatchConditions func(conditions interface{}, context Context, options ...MatchConditionsOptions) bool
	// FindUnsupportedCondition gives the first construct in conditions this SDK
	// does not know, such as an operator from a newer release, in words, or an
	// empty string when it knows them all, with the leaves readers name known
	// too. Conditions given as JSON text are parsed. MatchConditions answers such
	// conditions as not matching, so a package whose conditions tighten what it
	// accepts asks this first, to fail closed instead. It reports nothing.
	FindUnsupportedCondition func(conditions interface{}, readers map[string]ConditionReader) string
	// Evaluate answers for a package's own entry as a getter answers for a
	// flag, through every phase. The request's context is merged over the
	// instance's, and every module's BeforeEvaluation runs in registration order
	// with options whose Type is the request's type, such as "schema", and whose
	// Key is its key. The callback runs with the context that results and a
	// scope whose conditions answer in one dependency session, with the entry as
	// the requester of feature and variable leaves, and answers a reason and
	// details. The SDK builds the evaluation from them, with the request's Type
	// and Key, runs every module's AfterEvaluation on it, hands what comes back
	// to every ObserveEvaluation and returns it.
	//
	// The first failure is kept: a module's panic in any phase, the callback's
	// own panic or error, or a condition that cannot be answered, such as one
	// reading a dependency cycle. Once a condition has failed, every later one
	// does not match and the scope's Err returns the failure, and the answer is
	// Reason "error" with the Error, whatever the callback returns, with one
	// evaluation_error diagnostic and no AfterEvaluation. A callback that answers
	// no reason, or answers "error" instead of returning the error, fails too.
	// Build the package's public result from what comes back, since a module's
	// AfterEvaluation may change it.
	Evaluate func(request PackageEvaluationRequest, callback func(scope PackageEvaluationScope) (PackageAnswer, error)) Evaluation
	// Read reads a package's own entry without answering for it, such as a
	// form field's description: the context and every module's BeforeEvaluation
	// as Evaluate has them, then the body with a scope whose conditions answer
	// in one dependency session. AfterEvaluation does not run and nothing is
	// observed. A module that panics reports evaluation_error, and the read goes
	// on with the options before the modules. A condition that fails, such as a
	// dependency cycle, fails only itself, with an evaluation_error, and the
	// scope's Err stays nil.
	Read func(request PackageEvaluationRequest, body func(scope PackageEvaluationScope))
}

// PackageEvaluationRequest is what FeaturevisorModuleApi.Evaluate evaluates: a
// package's own type, such as "schema", which modules see as the evaluation's
// Type, the entry's key, and a context merged over the instance's.
type PackageEvaluationRequest struct {
	Type    string
	Key     string
	Context Context
}

// PackageEvaluationScope is what a package evaluation's callback reads with,
// for Evaluate and Read alike. Its conditions answer in one dependency session,
// which is not safe to use from several goroutines at once, so call a scope only
// from the goroutine running its callback. Separate package evaluations are safe
// from many goroutines.
type PackageEvaluationScope struct {
	// Context is the context after every module's BeforeEvaluation, as a getter's
	// conditions see it. It is shared with the evaluation and never changed by the
	// SDK, so read it and never change it.
	Context    Context
	evaluation *packageEvaluation
}

// MatchConditions answers conditions with the scope's context, in the
// evaluation's one dependency session, as FeaturevisorModuleApi.MatchConditions
// does otherwise. Readers answer leaves only the package knows, such as "input".
// In Evaluate, a condition that cannot be answered fails the evaluation, and
// every condition after it does not match.
func (s PackageEvaluationScope) MatchConditions(conditions interface{}, readers map[string]ConditionReader) bool {
	if s.evaluation == nil {
		return false
	}
	return s.evaluation.match(conditions, readers)
}

// Read gives what a condition's valueFrom reads, in the evaluation's one
// dependency session, with the entry as what asked for it: an attribute of the
// scope's context, or a global variable or a feature's variable with its path,
// by the keys "attribute", "variable", "feature" and "path". It gives false for
// a source with no value, which differs from a null one. In Evaluate, a read
// that fails, such as a variable that reads itself, fails the evaluation and
// reads nothing after it. In Read it fails only itself.
func (s PackageEvaluationScope) Read(source map[string]interface{}) (interface{}, bool) {
	if s.evaluation == nil {
		return nil, false
	}
	return s.evaluation.read(source)
}

// Err returns what failed the evaluation, a module or a condition that could not
// be answered, or nil while nothing has. Once it is not nil, Evaluate answers
// "error" whatever the callback returns, so a callback can stop there, and
// nothing it works out afterwards reaches anyone. It is always nil in Read, where
// a condition that fails fails only itself.
func (s PackageEvaluationScope) Err() error {
	if s.evaluation == nil {
		return nil
	}
	return s.evaluation.failure
}

// PackageAnswer is what a package's callback answers in FeaturevisorModuleApi.Evaluate:
// its own reason, such as "valid", and its own details, which modules see in the
// evaluation's Details. To fail, return an error instead: an answer of "error"
// fails the evaluation, as does one with no reason.
type PackageAnswer struct {
	Reason  EvaluationReason
	Details interface{}
}

// EvaluationSource says where an evaluation ObserveEvaluation sees came from.
type EvaluationSource string

const (
	// EvaluationSourceApplication is a read the application asked for, through a
	// getter, a child's or a package's method, a module's or an observer's included.
	EvaluationSourceApplication EvaluationSource = "application"
	// EvaluationSourceDependency is a read another evaluation asked for, through a
	// feature or variable leaf, a composition or a package's conditions.
	EvaluationSourceDependency EvaluationSource = "dependency"
	// EvaluationSourceBulk is a read GetFeatureEvaluations or GetVariableEvaluations
	// makes for its result, a child's included.
	EvaluationSourceBulk EvaluationSource = "bulk"
)

// ObserveEvaluationOptions is what ObserveEvaluation gets beside the evaluation.
type ObserveEvaluationOptions struct {
	// Source says where the evaluation came from.
	Source EvaluationSource
	// Context is the context after every module's BeforeEvaluation. It is the
	// evaluation's own map, shared and never changed by the SDK once observed, so
	// an observer may keep it, and read it from any goroutine, but must never
	// change it.
	Context Context
}

// ConditionReader returns the value a kind of condition leaf only a package
// knows refers to, such as {"input": "country", ...}, and whether there is one,
// since an absent value differs from a JSON null.
type ConditionReader func(path string) (interface{}, bool)

// MatchConditionsOptions names what is asking, such as Type "schema" and Key
// "signUp", which feature and variable leaves see as their DependencyOf, and
// readers for leaves only the package knows, such as "input".
type MatchConditionsOptions struct {
	Type    string
	Key     string
	Readers map[string]ConditionReader
}

// FeaturevisorModule represents a module that can participate in evaluation lifecycle.
type FeaturevisorModule struct {
	Name string `json:"name,omitempty"`

	Setup func(api FeaturevisorModuleApi) `json:"setup,omitempty"`
	// BeforeEvaluation runs before every evaluation, in registration order, and
	// changes it by returning changed options, with a new Context when it changes
	// the context, never by writing into the map it gets: one call's evaluations
	// may share a context, and the phase applies whole or not at all only for
	// what modules return. Returning no options, the zero EvaluateOptions, fails
	// the evaluation.
	BeforeEvaluation func(options EvaluateOptions) EvaluateOptions `json:"beforeEvaluation,omitempty"`
	BucketKey        ConfigureBucketKey                            `json:"bucketKey,omitempty"`
	BucketValue      ConfigureBucketValue                          `json:"bucketValue,omitempty"`
	// AfterEvaluation runs after every evaluation that completes, a package's
	// included, in registration order, and may replace it by returning a new
	// one, never by changing the maps or slices of the one it gets, since a
	// package may share its details between evaluations. A new one without a Key
	// gets the evaluation's. Returning no evaluation, the zero Evaluation, fails
	// the evaluation. An evaluation that failed, in any phase or while
	// evaluating, never reaches it. Check Type before changing one.
	AfterEvaluation func(evaluation Evaluation, options EvaluateOptions) Evaluation `json:"afterEvaluation,omitempty"`
	// ObserveEvaluation sees every evaluation the caller gets, errors included,
	// once each, after AfterEvaluation and once the evaluation's dependencies are
	// done, so an observer that evaluates starts an evaluation of its own. A
	// panic in it changes nothing, and is reported once per module and datafile
	// as module_observer_error. The evaluation is the caller's own: its pointers,
	// maps and slices are shared, so read them and never change them. Set it
	// before adding the module, since the SDK lists the observing modules when
	// modules change.
	ObserveEvaluation func(evaluation Evaluation, options ObserveEvaluationOptions) `json:"observeEvaluation,omitempty"`
	Close             func()                                                        `json:"close,omitempty"`
}

func getModuleName(module *FeaturevisorModule) string {
	if module == nil {
		return ""
	}

	return module.Name
}

// modulesManagerOptions contains options for creating a modules manager.
type modulesManagerOptions struct {
	Modules                            []*FeaturevisorModule
	ReportDiagnostic                   featurevisorDiagnosticReporter
	GetModuleApi                       func(module *FeaturevisorModule) FeaturevisorModuleApi
	ClearModuleDiagnosticSubscriptions func(module *FeaturevisorModule)
}

// moduleList is one membership of modules, never changed once published: every
// module in registration order, and those that observe, so an evaluation with
// no observer checks one length.
type moduleList struct {
	all       []*FeaturevisorModule
	observers []*FeaturevisorModule
}

var emptyModuleList = &moduleList{}

// modulesManager manages Featurevisor modules. Evaluations read the membership
// without a lock, and changes publish a new list under one.
type modulesManager struct {
	mu                                 sync.Mutex
	list                               atomic.Pointer[moduleList]
	reportDiagnostic                   featurevisorDiagnosticReporter
	getModuleApi                       func(module *FeaturevisorModule) FeaturevisorModuleApi
	clearModuleDiagnosticSubscriptions func(module *FeaturevisorModule)

	// failedObservers holds the modules whose ObserveEvaluation panicked for the
	// datafile of generation failedGeneration, so each is reported once per
	// datafile. Only an observer that panics reaches it.
	failedMu         sync.Mutex
	failedGeneration uint64
	failedObservers  []*FeaturevisorModule

	// settingUp holds the names of modules whose Setup is running, under mu, so
	// a module of the same name added meanwhile, from another goroutine or the
	// Setup itself, is a duplicate at once and never runs its own Setup.
	settingUp map[string]struct{}
}

// newModulesManager creates a new modules manager instance.
func newModulesManager(options modulesManagerOptions) *modulesManager {
	mm := &modulesManager{
		reportDiagnostic:                   options.ReportDiagnostic,
		getModuleApi:                       options.GetModuleApi,
		clearModuleDiagnosticSubscriptions: options.ClearModuleDiagnosticSubscriptions,
	}
	mm.list.Store(emptyModuleList)

	if options.Modules != nil {
		for _, module := range options.Modules {
			mm.Add(module)
		}
	}

	return mm
}

// publish installs a new membership, with the observers listed apart. Call it with mu held.
func (mm *modulesManager) publish(modules []*FeaturevisorModule) {
	next := &moduleList{all: modules}
	for _, module := range modules {
		if module.ObserveEvaluation != nil {
			next.observers = append(next.observers, module)
		}
	}
	mm.list.Store(next)
}

// Add adds a module to the modules manager.
func (mm *modulesManager) Add(module *FeaturevisorModule) FeaturevisorUnsubscribe {
	if module == nil {
		return nil
	}

	// The name is held from here until the module is published or its Setup fails.
	if !mm.holdName(module.Name) {
		mm.reportDiagnostic(FeaturevisorDiagnostic{
			Level:      LogLevelError,
			Code:       "duplicate_module",
			Message:    "Duplicate module name",
			ModuleName: module.Name,
		}, nil)
		return nil
	}

	if module.Setup != nil && mm.getModuleApi != nil {
		setupFailed := false
		func() {
			// A panic with nil fails the setup too, which recover reports as nothing when GODEBUG has panicnil=1.
			completed := false
			defer func() {
				if !completed {
					recovered := recover()
					setupFailed = true
					mm.releaseName(module.Name)
					if mm.clearModuleDiagnosticSubscriptions != nil {
						mm.clearModuleDiagnosticSubscriptions(module)
					}
					mm.reportDiagnostic(FeaturevisorDiagnostic{
						Level:         LogLevelError,
						Code:          "module_setup_error",
						Message:       "Module setup failed",
						ModuleName:    module.Name,
						OriginalError: recovered,
					}, nil)
					mm.closeModule(module)
				}
			}()
			module.Setup(mm.getModuleApi(module))
			completed = true
		}()
		if setupFailed {
			return nil
		}
	}

	mm.mu.Lock()
	current := mm.list.Load().all
	// A new slice on every change, so a list GetAll returned stays as it was.
	next := make([]*FeaturevisorModule, len(current), len(current)+1)
	copy(next, current)
	mm.publish(append(next, module))
	if module.Name != "" {
		delete(mm.settingUp, module.Name)
	}
	mm.mu.Unlock()

	return func() {
		mm.mu.Lock()
		moduleExists := false
		current := mm.list.Load().all
		for _, existingModule := range current {
			if existingModule == module {
				moduleExists = true
				break
			}
		}

		mm.publish(filterModules(current, func(existingModule *FeaturevisorModule) bool {
			return existingModule != module
		}))
		mm.mu.Unlock()
		mm.forgetObserverFailures(module)
		if mm.clearModuleDiagnosticSubscriptions != nil {
			mm.clearModuleDiagnosticSubscriptions(module)
		}
		if moduleExists {
			mm.closeModule(module)
		}
	}
}

// holdName reserves a module's name until it is published, and reports false
// when a module of that name is installed or still setting up. A module
// without a name is never a duplicate.
func (mm *modulesManager) holdName(name string) bool {
	if name == "" {
		return true
	}
	mm.mu.Lock()
	defer mm.mu.Unlock()
	if _, held := mm.settingUp[name]; held {
		return false
	}
	for _, existingModule := range mm.list.Load().all {
		if existingModule.Name == name {
			return false
		}
	}
	if mm.settingUp == nil {
		mm.settingUp = map[string]struct{}{}
	}
	mm.settingUp[name] = struct{}{}
	return true
}

// releaseName lets go of a name held for a module whose Setup failed.
func (mm *modulesManager) releaseName(name string) {
	if name == "" {
		return
	}
	mm.mu.Lock()
	delete(mm.settingUp, name)
	mm.mu.Unlock()
}

func (mm *modulesManager) closeModule(module *FeaturevisorModule) {
	if module == nil || module.Close == nil {
		return
	}

	completed := false
	defer func() {
		if completed {
			return
		}
		if r := recover(); mm.reportDiagnostic != nil {
			mm.reportDiagnostic(FeaturevisorDiagnostic{
				Level:         LogLevelError,
				Code:          "module_close_error",
				Message:       "Module close failed",
				ModuleName:    getModuleName(module),
				OriginalError: r,
			}, nil)
		}
	}()

	module.Close()
	completed = true
}

// Remove removes modules by name.
func (mm *modulesManager) Remove(name string) {
	mm.mu.Lock()
	removedModules := []*FeaturevisorModule{}
	keptModules := []*FeaturevisorModule{}

	for _, module := range mm.list.Load().all {
		if module.Name == name {
			removedModules = append(removedModules, module)
		} else {
			keptModules = append(keptModules, module)
		}
	}

	mm.publish(keptModules)
	mm.mu.Unlock()
	mm.forgetObserverFailures(removedModules...)

	if mm.clearModuleDiagnosticSubscriptions != nil {
		for _, module := range removedModules {
			mm.clearModuleDiagnosticSubscriptions(module)
		}
	}

	for _, module := range removedModules {
		mm.closeModule(module)
	}
}

// GetAll returns all modules, as a list nothing changes later, since every
// change makes a new one. Callers only read it, so evaluations copy nothing.
func (mm *modulesManager) GetAll() []*FeaturevisorModule {
	return mm.list.Load().all
}

// observers returns the modules that observe, as GetAll returns them all.
func (mm *modulesManager) observers() []*FeaturevisorModule {
	return mm.list.Load().observers
}

// CloseAll closes and removes all modules.
func (mm *modulesManager) CloseAll() {
	mm.mu.Lock()
	modules := mm.list.Load().all
	mm.list.Store(emptyModuleList)
	mm.mu.Unlock()
	mm.forgetObserverFailures(modules...)

	for _, module := range modules {
		if mm.clearModuleDiagnosticSubscriptions != nil {
			mm.clearModuleDiagnosticSubscriptions(module)
		}
		mm.closeModule(module)
	}
}

// observe hands an evaluation the caller gets to every observing module of a
// list read when observing begins, as each phase reads its own membership. An
// observer that panics changes nothing, and is reported once per module and
// datafile generation, while the observers after it still observe.
func (mm *modulesManager) observe(observers []*FeaturevisorModule, evaluation *Evaluation, source EvaluationSource, context Context, generation uint64) {
	options := ObserveEvaluationOptions{Source: source, Context: context}
	for _, module := range observers {
		if module.ObserveEvaluation != nil {
			mm.observeOne(module, evaluation, &options, generation)
		}
	}
}

func (mm *modulesManager) observeOne(module *FeaturevisorModule, evaluation *Evaluation, options *ObserveEvaluationOptions, generation uint64) {
	// A panic with nil is a panic too, which recover reports as nothing when GODEBUG has panicnil=1.
	completed := false
	defer func() {
		if completed {
			return
		}
		if recovered := recover(); mm.firstObserverFailure(module, generation) {
			mm.reportDiagnostic(FeaturevisorDiagnostic{
				Level:         LogLevelError,
				Code:          "module_observer_error",
				Message:       "observeEvaluation failed",
				ModuleName:    module.Name,
				OriginalError: recovered,
				Details:       map[string]interface{}{"type": string(evaluation.Type), "key": evaluation.Key},
			}, nil)
		}
	}()
	module.ObserveEvaluation(*evaluation, *options)
	completed = true
}

// firstObserverFailure records that a module's observer panicked during an
// evaluation of the datafile of a generation, and reports whether it is the
// first time for that datafile. A failure kept for an earlier datafile is let
// go when a later one fails, and one that arrives for an earlier datafile than
// the one kept is not reported again.
func (mm *modulesManager) firstObserverFailure(module *FeaturevisorModule, generation uint64) bool {
	mm.failedMu.Lock()
	defer mm.failedMu.Unlock()
	if generation < mm.failedGeneration {
		return false
	}
	if generation > mm.failedGeneration {
		mm.failedGeneration = generation
		mm.failedObservers = nil
	}
	for _, failed := range mm.failedObservers {
		if failed == module {
			return false
		}
	}
	mm.failedObservers = append(mm.failedObservers, module)
	return true
}

// forgetObserverFailures lets go of the failures recorded for modules that were
// removed, so the record never holds a module the instance no longer has.
func (mm *modulesManager) forgetObserverFailures(modules ...*FeaturevisorModule) {
	mm.failedMu.Lock()
	defer mm.failedMu.Unlock()
	if len(mm.failedObservers) == 0 {
		return
	}
	kept := mm.failedObservers[:0:0]
	for _, failed := range mm.failedObservers {
		removed := false
		for _, module := range modules {
			removed = removed || failed == module
		}
		if !removed {
			kept = append(kept, failed)
		}
	}
	mm.failedObservers = kept
}

// datafileSet lets go of the failures recorded for datafiles before the one of
// a generation, as JavaScript clears its record when a datafile is set. A failure
// already recorded for that datafile or a later one stays.
func (mm *modulesManager) datafileSet(generation uint64) {
	mm.failedMu.Lock()
	defer mm.failedMu.Unlock()
	if mm.failedGeneration < generation {
		mm.failedGeneration = generation
		mm.failedObservers = nil
	}
}

func filterModules(
	modules []*FeaturevisorModule,
	keep func(module *FeaturevisorModule) bool,
) []*FeaturevisorModule {
	result := []*FeaturevisorModule{}
	for _, module := range modules {
		if keep(module) {
			result = append(result, module)
		}
	}
	return result
}
