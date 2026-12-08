package featurevisor

import "sync"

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
	GetRevision      func() string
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
	// Evaluate evaluates a package's own entry as a getter evaluates a feature:
	// the request's context is merged over the instance's, and every module's
	// BeforeEvaluation runs in registration order with options whose Type is the
	// request's type, such as "schema", and whose Key is its key. The body reads
	// with the context that results, and every condition it matches answers in
	// this one dependency session, with the entry as the requester of feature and
	// variable leaves. A module that panics reports evaluation_error, and the
	// evaluation goes on with the options before the modules.
	Evaluate func(request PackageEvaluationRequest, body func(scope PackageEvaluationScope))
}

// PackageEvaluationRequest is what FeaturevisorModuleApi.Evaluate evaluates: a
// package's own type, such as "schema", which modules see as the evaluation's
// Type, the entry's key, and a context merged over the instance's.
type PackageEvaluationRequest struct {
	Type    string
	Key     string
	Context Context
}

// PackageEvaluationScope is what a package evaluation's body reads with. Its
// conditions answer in one dependency session, which is not safe to use from
// several goroutines at once, so call a scope only from the goroutine running
// its body. Separate package evaluations are safe from many goroutines.
type PackageEvaluationScope struct {
	// Context is the context after every module's BeforeEvaluation, as a getter's conditions see it.
	Context Context
	match   func(conditions interface{}, readers map[string]ConditionReader) bool
}

// MatchConditions answers conditions with the scope's context, in the
// evaluation's one dependency session, as FeaturevisorModuleApi.MatchConditions
// does otherwise. Readers answer leaves only the package knows, such as "input".
func (s PackageEvaluationScope) MatchConditions(conditions interface{}, readers map[string]ConditionReader) bool {
	if s.match == nil {
		return false
	}
	return s.match(conditions, readers)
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

	Setup            func(api FeaturevisorModuleApi)                                 `json:"setup,omitempty"`
	BeforeEvaluation func(options EvaluateOptions) EvaluateOptions                   `json:"beforeEvaluation,omitempty"`
	BucketKey        ConfigureBucketKey                                              `json:"bucketKey,omitempty"`
	BucketValue      ConfigureBucketValue                                            `json:"bucketValue,omitempty"`
	AfterEvaluation  func(evaluation Evaluation, options EvaluateOptions) Evaluation `json:"afterEvaluation,omitempty"`
	Close            func()                                                          `json:"close,omitempty"`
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

// modulesManager manages Featurevisor modules.
type modulesManager struct {
	mu                                 sync.RWMutex
	modules                            []*FeaturevisorModule
	reportDiagnostic                   featurevisorDiagnosticReporter
	getModuleApi                       func(module *FeaturevisorModule) FeaturevisorModuleApi
	clearModuleDiagnosticSubscriptions func(module *FeaturevisorModule)
}

// newModulesManager creates a new modules manager instance.
func newModulesManager(options modulesManagerOptions) *modulesManager {
	mm := &modulesManager{
		modules:                            make([]*FeaturevisorModule, 0),
		reportDiagnostic:                   options.ReportDiagnostic,
		getModuleApi:                       options.GetModuleApi,
		clearModuleDiagnosticSubscriptions: options.ClearModuleDiagnosticSubscriptions,
	}

	if options.Modules != nil {
		for _, module := range options.Modules {
			mm.Add(module)
		}
	}

	return mm
}

// Add adds a module to the modules manager.
func (mm *modulesManager) Add(module *FeaturevisorModule) FeaturevisorUnsubscribe {
	if module == nil {
		return nil
	}

	if module.Name != "" {
		for _, existingModule := range mm.GetAll() {
			if existingModule.Name == module.Name {
				mm.reportDiagnostic(FeaturevisorDiagnostic{
					Level:      LogLevelError,
					Code:       "duplicate_module",
					Message:    "Duplicate module name",
					ModuleName: module.Name,
				}, nil)
				return nil
			}
		}
	}

	if module.Setup != nil && mm.getModuleApi != nil {
		setupFailed := false
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					setupFailed = true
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
		}()
		if setupFailed {
			return nil
		}
	}

	mm.mu.Lock()
	if module.Name != "" {
		for _, existingModule := range mm.modules {
			if existingModule.Name == module.Name {
				mm.mu.Unlock()
				if mm.clearModuleDiagnosticSubscriptions != nil {
					mm.clearModuleDiagnosticSubscriptions(module)
				}
				mm.reportDiagnostic(FeaturevisorDiagnostic{
					Level: LogLevelError, Code: "duplicate_module", Message: "Duplicate module name", ModuleName: module.Name,
				}, nil)
				mm.closeModule(module)
				return nil
			}
		}
	}
	// A new slice on every change, so a list GetAll returned stays as it was.
	next := make([]*FeaturevisorModule, len(mm.modules), len(mm.modules)+1)
	copy(next, mm.modules)
	mm.modules = append(next, module)
	mm.mu.Unlock()

	return func() {
		mm.mu.Lock()
		moduleExists := false
		for _, existingModule := range mm.modules {
			if existingModule == module {
				moduleExists = true
				break
			}
		}

		mm.modules = filterModules(mm.modules, func(existingModule *FeaturevisorModule) bool {
			return existingModule != module
		})
		mm.mu.Unlock()
		if mm.clearModuleDiagnosticSubscriptions != nil {
			mm.clearModuleDiagnosticSubscriptions(module)
		}
		if moduleExists {
			mm.closeModule(module)
		}
	}
}

func (mm *modulesManager) closeModule(module *FeaturevisorModule) {
	if module == nil || module.Close == nil {
		return
	}

	defer func() {
		if r := recover(); r != nil && mm.reportDiagnostic != nil {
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
}

// Remove removes modules by name.
func (mm *modulesManager) Remove(name string) {
	mm.mu.Lock()
	removedModules := []*FeaturevisorModule{}
	keptModules := []*FeaturevisorModule{}

	for _, module := range mm.modules {
		if module.Name == name {
			removedModules = append(removedModules, module)
		} else {
			keptModules = append(keptModules, module)
		}
	}

	mm.modules = keptModules
	mm.mu.Unlock()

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
	mm.mu.RLock()
	defer mm.mu.RUnlock()
	return mm.modules
}

// CloseAll closes and removes all modules.
func (mm *modulesManager) CloseAll() {
	mm.mu.Lock()
	modules := append([]*FeaturevisorModule{}, mm.modules...)
	mm.modules = []*FeaturevisorModule{}
	mm.mu.Unlock()

	for _, module := range modules {
		if mm.clearModuleDiagnosticSubscriptions != nil {
			mm.clearModuleDiagnosticSubscriptions(module)
		}
		mm.closeModule(module)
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
