package featurevisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

type dependencyError struct{ message string }

func (e dependencyError) Error() string { return e.message }

var errVariableRequirementCycle error = dependencyError{message: "Circular dependency"}

type variableRequirementInputError struct{ message string }

func (e variableRequirementInputError) Error() string { return e.message }

func evaluationPanicError(recovered interface{}) error {
	if failed, ok := recovered.(failedFlag); ok {
		return failed.err
	}
	if err, ok := recovered.(moduleResultError); ok {
		return err
	}
	if err, ok := recovered.(error); ok {
		var dependency dependencyError
		if errors.As(err, &dependency) {
			return err
		}
	}
	if err, ok := recovered.(variableRequirementInputError); ok {
		return err
	}
	return fmt.Errorf("panic: %v", recovered)
}

// isDependencyFailure reports whether err fails the complete public call. Nested
// getters pass such failures upwards, so only the public call reports them.
func isDependencyFailure(err error) bool {
	var dependency dependencyError
	var input variableRequirementInputError
	return errors.As(err, &dependency) || errors.As(err, &input)
}

func propagateRequirementError(evaluation Evaluation) {
	if evaluation.Reason != EvaluationReasonError {
		return
	}
	var dependency dependencyError
	if errors.As(evaluation.Error, &dependency) {
		panic(dependency)
	}
	var inputError variableRequirementInputError
	if errors.As(evaluation.Error, &inputError) {
		panic(inputError)
	}
}

// stateSource is what an evaluation asks the instance or child it began on whether its state has changed.
type stateSource interface {
	version() uint64
	refresh(current *evaluateDependencies)
	currentStickyVariables() *StickyVariables
}

// evaluateParams contains parameters for evaluation
type evaluateParams struct {
	Type           EvaluationType
	FeatureKey     FeatureKey
	VariableKey    *VariableKey
	GlobalVariable bool
	// Key names a package's own entry, such as "signUp", when Type is the
	// package's type, such as "schema", in an evaluation FeaturevisorModuleApi.Evaluate makes.
	Key string
}

// evaluateDependencies contains dependencies for evaluation
type evaluateDependencies struct {
	Context                        Context
	DependencyOf                   *EvaluationDependency
	DependencyPurpose              string
	diagnosticReporter             *diagnosticReporter
	modulesManager                 *modulesManager
	instanceEvaluationDataProvider *instanceEvaluationDataProvider

	// Instance-internal sticky state. Consumers configure it on an instance.
	stickyFeatures          *StickyFeatures
	stickyVariables         *StickyVariables
	session                 *evaluationSession
	currentEvaluation       EvaluationDependency
	currentEvaluationGlobal bool
	requesterGlobalVariable bool
	// source says what changed on the instance since the evaluation began, one value instead of a closure each.
	source                stateSource
	storedContextSnapshot Context
	seenStateVersion      uint64

	DefaultVariationValue   *VariationValue
	DefaultVariableValue    VariableValue
	DefaultVariableValueSet bool

	// readers answer the leaves only a package knows, such as "input", in its conditions.
	readers map[string]ConditionReader
	// bulk marks the reads GetFeatureEvaluations and GetVariableEvaluations make
	// themselves, which observers see as bulk. It goes down the call in the
	// options, never on the instance, so another goroutine's read, and one an
	// observer or a module makes meanwhile, stays its own.
	bulk bool
}

// EvaluateOptions contains all options for evaluation
type EvaluateOptions struct {
	evaluateParams
	evaluateDependencies
}

// beforeModules runs every module's BeforeEvaluation in registration order, as a
// getter and a package evaluation do. The phase runs on one copy of the options,
// with the SDK's own fields left out, and what the modules set is written back
// only once every module has returned, so the phase applies whole or not at all:
// a module that panics leaves the options as they were.
func beforeModules(options *EvaluateOptions, modules []*FeaturevisorModule) {
	beforeModulesRunning(options, modules, nil)
}

// beforeModulesRunning runs the phase as beforeModules does, keeping the module
// it is running in running, when given, so a panic can be told whose it was.
func beforeModulesRunning(options *EvaluateOptions, modules []*FeaturevisorModule, running **FeaturevisorModule) {
	var public EvaluateOptions
	ran := false
	for _, module := range modules {
		if module.BeforeEvaluation == nil {
			continue
		}
		if running != nil {
			*running = module
		}
		if !ran {
			public = publicModuleOptions(*options)
			ran = true
		}
		// How the evaluation was reached is the SDK's to say, so each module sees it as it was.
		dependencyOf, purpose := public.DependencyOf, public.DependencyPurpose
		public = module.BeforeEvaluation(public)
		if noOptions(&public) {
			panic(moduleResultError{message: "beforeEvaluation of " + moduleNameOr(module) + " returned no options"})
		}
		public.DependencyOf, public.DependencyPurpose = dependencyOf, purpose
	}
	if ran {
		restoreModuleInternals(&public, options)
		*options = public
	}
}

// noOptions reports whether a module's BeforeEvaluation returned no options,
// the zero EvaluateOptions, which a Go hook returns where a JavaScript one
// returns nothing. Options a module builds of its own, with a context or a
// name, are options. Only options without a Type are looked at further.
func noOptions(options *EvaluateOptions) bool {
	return options.Type == "" && options.Key == "" && options.FeatureKey == "" && options.VariableKey == nil &&
		!options.GlobalVariable && options.Context == nil && options.DependencyOf == nil && options.DependencyPurpose == "" &&
		options.DefaultVariationValue == nil && options.DefaultVariableValue == nil && !options.DefaultVariableValueSet
}

// moduleResultError fails an evaluation whose module returned nothing from a
// hook, as the SDK says rather than as a panic of the module's.
type moduleResultError struct{ message string }

func (e moduleResultError) Error() string { return e.message }

// afterModules runs every module's AfterEvaluation in registration order, the
// membership read when the phase starts, each given the same options without
// the SDK's own fields. A module that returns no evaluation, one without a Type,
// fails the evaluation as a panic does, rather than reaching the caller as
// nothing. A new evaluation without a Key gets the evaluation's key before
// anything else sees it.
func afterModules(evaluation *Evaluation, options *EvaluateOptions, modules []*FeaturevisorModule) {
	var public EvaluateOptions
	ran := false
	key := evaluation.Key
	for _, module := range modules {
		if module.AfterEvaluation == nil {
			continue
		}
		if !ran {
			public = publicModuleOptions(*options)
			ran = true
		}
		*evaluation = module.AfterEvaluation(*evaluation, public)
		if evaluation.Type == "" {
			panic(moduleResultError{message: "afterEvaluation of " + moduleNameOr(module) + " returned no evaluation"})
		}
		if evaluation.Key == "" {
			evaluation.Key = key
		}
	}
}

// moduleNameOr names a module in an error, or says it has no name.
func moduleNameOr(module *FeaturevisorModule) string {
	if module.Name != "" {
		return module.Name
	}
	return "a module"
}

// evaluationSeen is what an evaluation tells its observers: whether it is one
// they see, which a dependency the session remembered is not, and the context
// and names after every BeforeEvaluation, or as asked when that phase failed.
type evaluationSeen struct {
	observable bool
	named      evaluateParams
	context    Context
}

// evaluationKey names the datafile entry an evaluation reads: a global
// variable's own key, or the feature's.
func evaluationKey(params evaluateParams) string {
	if params.GlobalVariable {
		if params.VariableKey != nil {
			return *params.VariableKey
		}
		return ""
	}
	return string(params.FeatureKey)
}

// evaluateWithModules evaluates a feature, a feature's variable or a global
// variable through every module phase, then, once its dependency session has
// ended, hands what the caller gets to the observing modules. A dependency the
// session remembered was observed when it was evaluated, and one that failed is
// seen through the error of the evaluation that asked for it.
func evaluateWithModules(opts EvaluateOptions) Evaluation {
	var seen evaluationSeen
	evaluation := evaluateInSession(opts, &seen)
	if !seen.observable {
		return evaluation
	}
	if observers := opts.modulesManager.observers(); len(observers) > 0 {
		// The source comes from the options the call began with, which no module's options replace.
		source := EvaluationSourceApplication
		if opts.DependencyOf != nil {
			if evaluation.Reason == EvaluationReasonError && isDependencyFailure(evaluation.Error) {
				return evaluation
			}
			source = EvaluationSourceDependency
		} else if opts.bulk {
			source = EvaluationSourceBulk
		}
		opts.modulesManager.observe(observers, &evaluation, source, seen.context, opts.instanceEvaluationDataProvider.generation)
	}
	return evaluation
}

func evaluateInSession(opts EvaluateOptions, seen *evaluationSeen) (evaluation Evaluation) {
	if opts.session == nil {
		opts.session = &evaluationSession{}
	}
	publicCall := opts.DependencyOf == nil
	if publicCall {
		defer func() {
			opts.session.memo = nil
			opts.session.active = nil
			opts.session.frames = nil
			opts.session.rootFrames = [2]evaluationFrameIdentity{}
			opts.session.rootFrameCount = 0
			opts.session.segments = nil
			opts.session.depth = 0
			opts.session.stickyFeatures = nil
			opts.session.stickyVariables = nil
			opts.session.contextSnapshot = nil
			opts.session.snapshotTaken = false
		}()
	}
	if opts.DependencyOf != nil && opts.source != nil {
		opts.source.refresh(&opts.evaluateDependencies)
	}
	originalFrame := frameIdentity(opts)
	if opts.session.depth+len(opts.session.segments) > 256 {
		return Evaluation{Type: opts.Type, FeatureKey: opts.FeatureKey, VariableKey: opts.VariableKey, Reason: EvaluationReasonError, Error: dependencyError{message: "Evaluation dependency depth exceeded"}}
	}
	if opts.session.hasFrame(originalFrame) {
		return Evaluation{Type: opts.Type, FeatureKey: opts.FeatureKey, VariableKey: opts.VariableKey,
			Reason: EvaluationReasonError, Error: errVariableRequirementCycle}
	}
	cacheKey, cacheable := opts.session.key(opts)
	// remembered says the context has a snapshot, which a nil context has too, as nil.
	var contextSnapshot Context
	remembered := false
	if cacheable {
		if opts.session.snapshotTaken && sameContext(opts.session.contextSnapshot, opts.Context) {
			contextSnapshot, remembered = opts.session.contextSnapshot, true
		} else if snapshot, okay := snapshotContext(opts.Context); okay {
			contextSnapshot, remembered = snapshot, true
			opts.session.contextSnapshot, opts.session.snapshotTaken = snapshot, true
		}
	}
	startVersion := cacheKey.version
	if !cacheable && opts.source != nil {
		startVersion = opts.source.version()
	}
	if remembered && opts.session.memo != nil {
		for _, cached := range opts.session.memo[cacheKey] {
			// The snapshot was just compared with the context, so an entry kept with it needs no walk.
			if sameSnapshot(cached.context, contextSnapshot) || sameContext(cached.context, opts.Context) {
				// The snapshot is private to prerequisite comparisons.
				return cached.value
			}
		}
	}
	// From here on the evaluation is one of its own, named as asked until every
	// BeforeEvaluation has run, since that phase applies whole or not at all.
	seen.observable = true
	seen.named = opts.evaluateParams
	seen.context = opts.Context
	rootFrame := opts.session.depth == 0
	if rootFrame {
		opts.session.rootFrames[0] = originalFrame
		opts.session.rootFrameCount = 1
	} else {
		if opts.session.frames == nil {
			opts.session.frames = make(map[evaluationFrameIdentity]int)
		}
		opts.session.frames[originalFrame]++
	}
	opts.session.depth++
	defer func() {
		opts.session.depth--
		if rootFrame {
			opts.session.rootFrames = [2]evaluationFrameIdentity{}
			opts.session.rootFrameCount = 0
			return
		}
		opts.session.frames[originalFrame]--
		if opts.session.frames[originalFrame] == 0 {
			delete(opts.session.frames, originalFrame)
		}
	}()
	// completed tells a return from a panic, a nil one included, which recover
	// cannot tell apart from no panic when GODEBUG has panicnil=1.
	completed := false
	// options is the evaluation's options once BeforeEvaluation has run, and the
	// caller's until then, so a failure in that phase gives the caller's defaults.
	options := opts
	defer func() {
		if !completed {
			r := recover()
			// Return error evaluation when panic occurs (matching TypeScript behavior)
			// A failed evaluation is named as a successful one would be.
			evaluation = Evaluation{
				Type:        seen.named.Type,
				Key:         evaluationKey(seen.named),
				FeatureKey:  seen.named.FeatureKey,
				VariableKey: seen.named.VariableKey,
				Reason:      EvaluationReasonError,
				Error:       evaluationPanicError(r),
			}
			// The call's default applies whatever failed.
			applyCallDefaults(&evaluation, options)
			if !isDependencyFailure(evaluation.Error) {
				opts.diagnosticReporter.Error("panic during evaluation", logDetails{
					"error": r,
				})
			}
		}
		if publicCall && evaluation.Reason == EvaluationReasonError && isDependencyFailure(evaluation.Error) {
			opts.diagnosticReporter.Error("panic during evaluation", logDetails{
				"error": evaluation.Error,
			})
		}
		stateStable := opts.source == nil || opts.source.version() == startVersion
		// A failure the whole call shares is never remembered. Checked only for an error,
		// since the check's targets would be allocated on every evaluation otherwise.
		if cacheable && remembered && stateStable && sameContext(contextSnapshot, opts.Context) && (evaluation.Error == nil || !isDependencyFailure(evaluation.Error)) {
			if opts.session.memo == nil {
				opts.session.memo = make(map[evaluationMemoKey][]evaluationMemoEntry)
			}
			if snapshot, okay := memoDependencyEvaluation(evaluation, opts.DependencyPurpose == "composition"); okay {
				opts.session.memo[cacheKey] = append(opts.session.memo[cacheKey], evaluationMemoEntry{context: contextSnapshot, value: snapshot})
			}
		}
	}()

	modulesManager := opts.modulesManager
	modules := modulesManager.GetAll()

	beforeModules(&options, modules)
	seen.named = options.evaluateParams
	seen.context = options.Context
	transformedFrame := frameIdentity(options)
	if transformedFrame != originalFrame {
		if rootFrame {
			opts.session.rootFrames[1] = transformedFrame
			opts.session.rootFrameCount = 2
		} else {
			opts.session.frames[transformedFrame]++
			defer func() {
				opts.session.frames[transformedFrame]--
				if opts.session.frames[transformedFrame] == 0 {
					delete(opts.session.frames, transformedFrame)
				}
			}()
		}
	}
	if options.source != nil {
		if options.DependencyOf != nil {
			options.source.refresh(&options.evaluateDependencies)
		} else if options.GlobalVariable {
			options.stickyVariables = options.source.currentStickyVariables()
		}
	}
	options.currentEvaluation = *dependencyOf(options)
	options.currentEvaluationGlobal = options.GlobalVariable

	// evaluate
	if options.GlobalVariable {
		evaluation = evaluateGlobalVariable(options)
	} else {
		evaluation = evaluate(options)
	}

	evaluation.Key = evaluationKey(options.evaluateParams)

	// A dependency that failed fails the evaluation that asked for it, so this
	// one did not complete: no AfterEvaluation, and the call's default as for
	// every failure.
	if evaluation.Reason == EvaluationReasonError && isDependencyFailure(evaluation.Error) {
		applyCallDefaults(&evaluation, options)
		completed = true
		return evaluation
	}

	applyCallDefaults(&evaluation, options)

	// Only an evaluation that completes goes to AfterEvaluation. One that failed
	// while evaluating, such as when a module's BucketKey panicked, keeps the
	// call's default and is seen by observers alone, as every failure is.
	if evaluation.Reason == EvaluationReasonError {
		completed = true
		return evaluation
	}

	// run after modules
	afterModules(&evaluation, &options, modulesManager.GetAll())
	if options.DependencyOf != nil && evaluation.Type == EvaluationTypeVariable {
		evaluation.VariableValue = normalizedGetterValue(evaluation, options.diagnosticReporter)
		evaluation.getterValueNormalized = true
	}
	completed = true
	return evaluation
}

// applyCallDefaults gives a variation or a variable with no value the call's
// default, one that failed wherever it failed or one with nothing to serve.
func applyCallDefaults(evaluation *Evaluation, options EvaluateOptions) {
	// default: variation
	if options.DefaultVariationValue != nil &&
		evaluation.Type == EvaluationTypeVariation &&
		evaluation.VariationValue == nil {
		evaluation.VariationValue = options.DefaultVariationValue
	}

	// default: variable
	if options.DefaultVariableValueSet &&
		evaluation.Type == EvaluationTypeVariable &&
		!evaluation.variableValueSet && evaluation.VariableValue == nil {
		evaluation.VariableValue = options.DefaultVariableValue
		evaluation.variableValueSet = true
	}
}

func cleanRequiredFeatureDependencies(dependencies evaluateDependencies) evaluateDependencies {
	if dependencies.source != nil {
		dependencies.source.refresh(&dependencies)
	}
	dependencies.DefaultVariationValue = nil
	dependencies.DefaultVariableValue = nil
	dependencies.DefaultVariableValueSet = false
	dependencies.DependencyOf = &dependencies.currentEvaluation
	dependencies.DependencyPurpose = "condition"
	// A feature or variable read is evaluated as itself, never with a package's readers.
	dependencies.readers = nil
	dependencies.requesterGlobalVariable = dependencies.currentEvaluationGlobal
	return dependencies
}

// featureLeaf is a feature leaf as written: the feature, whether it must be
// enabled, and the variation it must have. A leaf whose enabled is set but not
// true or false, or whose variation is set but not text, is evaluated as written
// and never matches, as JavaScript compares them.
type featureLeaf struct {
	feature            FeatureKey
	enabled            bool
	variation          *VariationValue
	malformedEnabled   bool
	malformedVariation bool
}

func requiredFeatureParts(required RequiredFeature) (featureLeaf, bool) {
	switch value := required.(type) {
	case string:
		return featureLeaf{feature: FeatureKey(value), enabled: true}, true
	case RequiredFeatureOptions:
		leaf := featureLeaf{feature: value.Feature, enabled: true, variation: value.Variation}
		if value.Enabled != nil {
			leaf.enabled = *value.Enabled
		}
		return leaf, value.Feature != ""
	case map[string]interface{}:
		if feature, ok := value["feature"].(string); ok {
			leaf := featureLeaf{feature: FeatureKey(feature), enabled: true}
			if raw, found := value["enabled"]; found && raw != nil {
				enabled, isBool := raw.(bool)
				leaf.enabled, leaf.malformedEnabled = enabled, !isBool
			}
			if raw, found := value["variation"]; found {
				text, isText := raw.(string)
				parsed := VariationValue(text)
				leaf.variation, leaf.malformedVariation = &parsed, !isText
			}
			return leaf, feature != ""
		}
	}
	return featureLeaf{enabled: true}, false
}

func groupValues(value interface{}, key string) ([]interface{}, bool) {
	group, ok := value.(map[string]interface{})
	if !ok {
		return nil, false
	}
	values, ok := group[key].([]interface{})
	return values, ok
}

func requiredFeaturesAreMatched(requiredFeatures []RequiredFeature, dependencies evaluateDependencies) bool {
	dependencies = cleanRequiredFeatureDependencies(dependencies)
	var match func(RequiredFeature) bool
	match = func(required RequiredFeature) bool {
		if values, ok := groupValues(required, "and"); ok {
			for _, value := range values {
				if !match(value) {
					return false
				}
			}
			return true
		}
		if values, ok := groupValues(required, "or"); ok {
			for _, value := range values {
				if match(value) {
					return true
				}
			}
			return false
		}
		if values, ok := groupValues(required, "not"); ok {
			if len(values) == 0 {
				return false
			}
			for _, value := range values {
				if !match(value) {
					return true
				}
			}
			return false
		}
		leaf, ok := requiredFeatureParts(required)
		if !ok {
			return false
		}
		flag := evaluateWithModules(EvaluateOptions{
			evaluateParams:       evaluateParams{Type: EvaluationTypeFlag, FeatureKey: leaf.feature},
			evaluateDependencies: dependencies,
		})
		propagateRequirementError(flag)
		if leaf.malformedEnabled || (flag.Enabled != nil && *flag.Enabled) != leaf.enabled {
			return false
		}
		if leaf.variation != nil {
			variation := evaluateWithModules(EvaluateOptions{
				evaluateParams:       evaluateParams{Type: EvaluationTypeVariation, FeatureKey: leaf.feature},
				evaluateDependencies: dependencies,
			})
			propagateRequirementError(variation)
			var actual *VariationValue
			if variation.VariationValue != nil {
				actual = variation.VariationValue
			} else if variation.Variation != nil {
				value := variation.Variation.Value
				actual = &value
			}
			if leaf.malformedVariation || actual == nil || *actual != *leaf.variation {
				return false
			}
		}
		return true
	}
	for _, required := range requiredFeatures {
		if !match(required) {
			return false
		}
	}
	return true
}

func variableOverrideIsMatched(override VariableOverride, dependencies evaluateDependencies) bool {
	return override.Conditions != nil && conditionsAreMatched(override.Conditions, dependencies)
}

type variableRequirementIdentity struct {
	Feature  string
	Variable string
}

func requiredVariableParts(required RequiredVariable) (RequiredVariableOptions, bool) {
	if value, ok := required.(RequiredVariableOptions); ok {
		return value, value.Variable != ""
	}
	value, ok := required.(map[string]interface{})
	if !ok {
		return RequiredVariableOptions{}, false
	}
	if _, isGroup := value["and"]; isGroup {
		return RequiredVariableOptions{}, false
	}
	if _, isGroup := value["or"]; isGroup {
		return RequiredVariableOptions{}, false
	}
	if _, isGroup := value["not"]; isGroup {
		return RequiredVariableOptions{}, false
	}
	key, ok := value["variable"].(string)
	if !ok || key == "" {
		return RequiredVariableOptions{}, false
	}
	operator, _ := value["operator"].(string)
	parsed := RequiredVariableOptions{Variable: key, Operator: Operator(operator), Path: value["path"], Value: value["value"]}
	_, parsed.valueSet = value["value"]
	if feature, ok := value["feature"].(string); ok {
		parsed.Feature = &feature
	}
	if flags, ok := value["regexFlags"].(string); ok {
		parsed.RegexFlags = &flags
	}
	return parsed, true
}

func normalizedGetterValue(evaluation Evaluation, diagnostics *diagnosticReporter) VariableValue {
	if evaluation.getterValueNormalized {
		return evaluation.VariableValue
	}
	if !evaluation.variableValueSet && evaluation.VariableValue == nil {
		return nil
	}
	value := evaluation.VariableValue
	variableType := VariableType("")
	if evaluation.GlobalVariable != nil {
		variableType = evaluation.GlobalVariable.Type
	}
	if evaluation.VariableSchema != nil {
		variableType = evaluation.VariableSchema.Type
	}
	if variableType == VariableTypeJSON && (evaluation.GlobalVariable == nil || evaluation.GlobalVariable.Compose == nil) {
		raw, ok := value.(string)
		if !ok {
			return value
		}
		var parsed interface{}
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			if diagnostics != nil {
				details := logDetails{
					"variableKey": stringValue(evaluation.VariableKey),
					"error":       err,
				}
				if evaluation.FeatureKey != "" {
					details["featureKey"] = evaluation.FeatureKey
				}
				diagnostics.Error("getVariable failed", details)
			}
			return nil
		}
		return parsed
	}
	if evaluation.Reason == EvaluationReasonVariableDefault {
		return getValueByType(value, string(variableType))
	}
	return value
}

// evaluateRequiredVariable evaluates a variable a comparison reads, as a
// dependency, and says whether it has a value. A variable with no value, an
// unknown one or a disabled feature's without a disabledValue, has none.
func evaluateRequiredVariable(required RequiredVariableOptions, dependencies evaluateDependencies) (VariableValue, bool) {
	if dependencies.session == nil {
		dependencies.session = &evaluationSession{}
	}
	if dependencies.session.active == nil {
		dependencies.session.active = map[variableRequirementIdentity]bool{}
	}
	feature := ""
	if required.Feature != nil {
		feature = *required.Feature
	}
	identity := variableRequirementIdentity{Feature: feature, Variable: required.Variable}
	reentered := dependencies.session.active[identity]
	if !reentered && required.Feature != nil {
		reentered = dependencies.session.hasFrame(evaluationFrameIdentity{Type: EvaluationTypeVariable, Feature: feature, Variable: required.Variable, HasVariable: true})
	}
	if reentered {
		// A feature's rules that read a variable the feature does not have read it again
		// while working out whether the feature is enabled, as its getter does first. A
		// variable that does not exist has no value, so this is no cycle: it is missing.
		if required.Feature != nil && !featureHasVariable(dependencies.instanceEvaluationDataProvider, feature, required.Variable) {
			return nil, false
		}
		if dependencies.session.active[identity] {
			panic(errVariableRequirementCycle)
		}
	}
	dependencies.session.active[identity] = true
	defer delete(dependencies.session.active, identity)
	clean := cleanRequiredFeatureDependencies(dependencies)
	key := VariableKey(required.Variable)
	params := evaluateParams{Type: EvaluationTypeVariable, VariableKey: &key}
	if required.Feature == nil {
		params.GlobalVariable = true
	} else {
		params.FeatureKey = *required.Feature
	}
	evaluation := evaluateWithModules(EvaluateOptions{evaluateParams: params, evaluateDependencies: clean})
	propagateRequirementError(evaluation)
	return normalizedGetterValue(evaluation, dependencies.diagnosticReporter), evaluation.variableValueSet || evaluation.VariableValue != nil
}

// featureHasVariable says whether a feature exists and its variablesSchema names the variable.
func featureHasVariable(provider *instanceEvaluationDataProvider, featureKey string, variable string) bool {
	definition := provider.getFeatureForEvaluation(featureKey)
	if definition == nil {
		return false
	}
	_, exists := definition.VariablesSchema[variable]
	return exists
}

// requiredVariableValueAtPath reads a compiled path into a variable's value,
// and says whether the path found something. Object keys read own properties,
// and on an array a canonical decimal reads an element and "length" its length.
// Nothing is found in a variable with no value, unless the caller reads it as null.
func requiredVariableValueAtPath(value interface{}, present bool, compiled interface{}) (interface{}, bool) {
	if compiled == nil {
		return value, present
	}
	path, pathOK := compiled.([]interface{})
	if !pathOK {
		panic(variableRequirementInputError{message: "Variable requirement path must be compiled"})
	}
	for _, part := range path {
		if key, ok := part.(string); ok {
			if unsafeMutationKeys[key] {
				panic(variableRequirementInputError{message: "Unsafe variable requirement path"})
			}
			if objectValue, objectOK := variableObjectEntry(value, key); objectOK {
				value = objectValue
				continue
			}
			if values, arrayOK := variableArrayValues(value); arrayOK {
				if key == "length" {
					value = len(values)
					continue
				}
				index, err := strconv.ParseUint(key, 10, 64)
				if err == nil && strconv.FormatUint(index, 10) == key && index < uint64(len(values)) {
					value = values[index]
					continue
				}
			}
			return nil, false
		}
		index, indexOK := mutationIndex(part)
		values, arrayOK := variableArrayValues(value)
		if !indexOK || !arrayOK || index >= len(values) {
			return nil, false
		}
		value = values[index]
	}
	// An empty path walks nowhere, so it finds a value only where there is one.
	return value, present
}

func requiredVariablesAreMatched(requirements []RequiredVariable, dependencies evaluateDependencies) bool {
	var match func(RequiredVariable) bool
	match = func(required RequiredVariable) bool {
		if values, ok := groupValues(required, "and"); ok {
			for _, value := range values {
				if !match(value) {
					return false
				}
			}
			return true
		}
		if values, ok := groupValues(required, "or"); ok {
			for _, value := range values {
				if match(value) {
					return true
				}
			}
			return false
		}
		if values, ok := groupValues(required, "not"); ok {
			if len(values) == 0 {
				return false
			}
			for _, value := range values {
				if !match(value) {
					return true
				}
			}
			return false
		}
		leaf, ok := requiredVariableParts(required)
		if !ok {
			return false
		}
		value, present := evaluateRequiredVariable(leaf, dependencies)
		// A variable with no value has always compared as null with a literal when it is
		// read whole, with no path or an empty one, though not through a path into it.
		whole := leaf.Path == nil
		if path, isList := leaf.Path.([]interface{}); isList && len(path) == 0 {
			whole = true
		}
		value, exists := requiredVariableValueAtPath(value, present || whole, leaf.Path)
		conditionValue := (*ConditionValue)(nil)
		if leaf.valueSet || leaf.Value != nil || (leaf.Operator != OperatorExists && leaf.Operator != OperatorNotExists && leaf.Operator != OperatorIsNull && leaf.Operator != OperatorNotNull) {
			conditionValue = &leaf.Value
		}
		return valueIsMatched(value, exists, leaf.Operator, conditionValue, leaf.RegexFlags, dependencies.instanceEvaluationDataProvider.getRegex)
	}
	for _, required := range requirements {
		if !match(required) {
			return false
		}
	}
	return true
}

func variableValueFromPointer(value *VariableValue) VariableValue {
	if value == nil {
		return nil
	}
	return *value
}

func evaluateGlobalVariable(options EvaluateOptions) Evaluation {
	key := GlobalVariableKey("")
	if options.VariableKey != nil {
		key = GlobalVariableKey(*options.VariableKey)
	}
	variable := options.instanceEvaluationDataProvider.GetGlobalVariable(key)
	base := Evaluation{Type: EvaluationTypeVariable, VariableKey: options.VariableKey, Reason: EvaluationReasonVariableNotFound}
	if options.stickyVariables != nil {
		if value, ok := (*options.stickyVariables)[key]; ok {
			base.Reason = EvaluationReasonSticky
			base.GlobalVariable = variable
			base.VariableValue = value
			base.variableValueSet = true
			return base
		}
	}
	if variable == nil {
		return base
	}
	base.GlobalVariable = variable
	if variable.Deprecated != nil && *variable.Deprecated {
		options.diagnosticReporter.Warn("variable is deprecated", logDetails{"variableKey": key})
	}
	if variable.Conditions != nil && !conditionsAreMatched(variable.Conditions, options.evaluateDependencies) {
		base.Reason = EvaluationReasonConditionsUnmet
		base.Conditions = variable.Conditions
		base.variableValueSet = variable.Compose != nil
		if variable.Compose == nil && variable.UseDefaultWhenDisabled {
			base.VariableValue = variable.DefaultValue
			base.variableValueSet = variable.defaultValueSet || variable.DefaultValue != nil
		} else if variable.disabledValueSet || variable.DisabledValue != nil {
			base.VariableValue = freshComposedValue(variable, variable.DisabledValue)
			base.variableValueSet = true
		}
		return base
	}
	initialValue := variable.DefaultValue
	if variable.Compose != nil {
		initialValue = composeValue(variable.Compose, options.evaluateDependencies)
	}
	if variable.OverrideProgram != nil {
		value := initialValue
		matchedPaths := [][]string{}
		for index := 0; index < len(variable.OverrideProgram); {
			step := variable.OverrideProgram[index]
			override := VariableOverride{Key: &step.Key, KeyPath: step.KeyPath, Conditions: step.Conditions}
			matched := variableOverrideIsMatched(override, options.evaluateDependencies)
			if matched {
				next, err := ApplyVariableOperations(value, step.Operations)
				if err != nil {
					panic(err)
				}
				value = next
				path := step.KeyPath
				if len(path) == 0 {
					path = []string{step.Key}
				}
				matchedPaths = append(matchedPaths, append([]string{}, path...))
				base.Reason = EvaluationReasonVariableOverrideRule
				base.VariableValue = freshComposedValue(variable, value)
				base.variableValueSet = true
				matchedIndex := index
				base.VariableOverrideIndex = &matchedIndex
				base.VariableOverrideKey = &step.Key
				base.VariableOverridePath = step.KeyPath
				base.VariableOverridePaths = append([][]string{}, matchedPaths...)
			}
			nextValue := step.OnMiss
			if matched {
				nextValue = step.OnMatch
			}
			next, validNext := mutationIndex(nextValue)
			if !validNext || next <= index || next > len(variable.OverrideProgram) {
				panic("Invalid variable override program jump")
			}
			index = next
		}
		if base.Reason == EvaluationReasonVariableOverrideRule {
			return base
		}
	} else {
		for index, override := range variable.Overrides {
			if variableOverrideIsMatched(override, options.evaluateDependencies) {
				base.Reason = EvaluationReasonVariableOverrideRule
				base.VariableValue = freshComposedValue(variable, override.Value)
				base.variableValueSet = true
				base.VariableOverrideIndex = &index
				base.VariableOverrideKey = override.Key
				base.VariableOverridePath = override.KeyPath
				return base
			}
		}
	}
	base.Reason = EvaluationReasonVariableDefault
	if variable.Compose != nil {
		base.Reason = EvaluationReasonVariableComposed
	}
	base.VariableValue = initialValue
	base.variableValueSet = variable.Compose != nil || variable.defaultValueSet || variable.DefaultValue != nil
	return base
}

// evaluate evaluates a feature, and answers error for a panic in its
// evaluation, such as a module's bucket hooks', a nil one included, reported
// once.
func evaluate(options EvaluateOptions) Evaluation {
	return evaluateReporting(options, true)
}

// failedFlag carries the failure of the flag a variation or a variable reads
// first, which fails that evaluation, so it is reported once, by that
// evaluation, and keeps its own error.
type failedFlag struct{ err error }

// evaluateReporting evaluates a feature as evaluate does, reporting a failure
// only when report is set. The flag a variation or a variable reads first is
// not reported, since its failure fails that evaluation, which reports it.
func evaluateReporting(options EvaluateOptions, report bool) (evaluation Evaluation) {
	completed := false
	defer func() {
		if !completed {
			r := recover()
			// Return an error evaluation. evaluateWithModules reports dependency
			// failures once, for the public call.
			evaluation = Evaluation{
				Type:        options.Type,
				FeatureKey:  options.FeatureKey,
				VariableKey: options.VariableKey,
				Reason:      EvaluationReasonError,
				Error:       evaluationPanicError(r),
			}
			if report && !isDependencyFailure(evaluation.Error) {
				if failed, isFlag := r.(failedFlag); isFlag {
					r = failed.err
				}
				options.diagnosticReporter.Error("panic in evaluate", logDetails{
					"panic": r,
				})
			}
		}
	}()
	evaluation = evaluateFeature(options)
	completed = true
	return evaluation
}

// evaluateFeature evaluates a feature, its variation or one of its variables.
func evaluateFeature(options EvaluateOptions) (evaluation Evaluation) {
	// feature not found
	feature := options.instanceEvaluationDataProvider.getFeatureForEvaluation(options.FeatureKey)
	if feature == nil {
		evaluation = Evaluation{
			Type:       options.Type,
			FeatureKey: options.FeatureKey,
			Reason:     EvaluationReasonFeatureNotFound,
		}

		options.diagnosticReporter.Warn("feature not found", logDetails{"evaluation": evaluation})

		return evaluation
	}

	// feature: deprecated
	if options.Type == EvaluationTypeFlag && feature.Deprecated != nil && *feature.Deprecated {
		options.diagnosticReporter.Warn("feature is deprecated", logDetails{
			"featureKey": options.FeatureKey,
		})
	}

	// Resolve disabled values before sticky payloads and variation availability,
	// matching the JavaScript evaluation order.
	/**
	 * Root flag evaluation
	 */
	var flag Evaluation
	if options.Type != EvaluationTypeFlag {
		// needed by variation and variable evaluations
		flag = evaluateReporting(EvaluateOptions{
			evaluateParams: evaluateParams{
				Type:       EvaluationTypeFlag,
				FeatureKey: options.FeatureKey,
			},
			evaluateDependencies: options.evaluateDependencies,
		}, false)
		// A flag that failed fails this evaluation, which reports it once.
		if flag.Reason == EvaluationReasonError {
			panic(failedFlag{err: flag.Error})
		}

		if flag.Enabled == nil || !*flag.Enabled {
			evaluation = Evaluation{
				Type:       options.Type,
				FeatureKey: options.FeatureKey,
				Reason:     EvaluationReasonDisabled,
			}

			// serve variable default value if feature is disabled (if explicitly specified)
			if options.Type == EvaluationTypeVariable {
				if feature != nil && options.VariableKey != nil && feature.VariablesSchema != nil {
					if variableSchema, exists := feature.VariablesSchema[*options.VariableKey]; exists {
						if variableSchema.disabledValueSet {
							// disabledValue: <value>
							evaluation = Evaluation{
								Type:           options.Type,
								FeatureKey:     options.FeatureKey,
								Reason:         EvaluationReasonVariableDisabled,
								VariableKey:    options.VariableKey,
								VariableValue:  variableValueFromPointer(variableSchema.DisabledValue),
								VariableSchema: &variableSchema,
								Enabled:        &[]bool{false}[0],
							}
							evaluation.variableValueSet = true
						} else if variableSchema.UseDefaultWhenDisabled != nil && *variableSchema.UseDefaultWhenDisabled {
							// useDefaultWhenDisabled: true
							evaluation = Evaluation{
								Type:           options.Type,
								FeatureKey:     options.FeatureKey,
								Reason:         EvaluationReasonVariableDefault,
								VariableKey:    options.VariableKey,
								VariableValue:  variableSchema.DefaultValue,
								VariableSchema: &variableSchema,
								Enabled:        &[]bool{false}[0],
							}
							evaluation.variableValueSet = variableSchema.defaultValueSet
						}
					}
				}
			}

			// serve disabled variation value if feature is disabled (if explicitly specified)
			if options.Type == EvaluationTypeVariation && feature != nil && feature.DisabledVariationValue != nil {
				evaluation = Evaluation{
					Type:           options.Type,
					FeatureKey:     options.FeatureKey,
					Reason:         EvaluationReasonVariationDisabled,
					VariationValue: feature.DisabledVariationValue,
					Enabled:        &[]bool{false}[0],
				}
			}

			options.diagnosticReporter.debugEvaluation("feature is disabled", evaluation)

			return evaluation
		}
	}

	/**
	 * Sticky
	 */
	if options.stickyFeatures != nil {
		if stickyFeature, exists := (*options.stickyFeatures)[options.FeatureKey]; exists {
			// flag
			if options.Type == EvaluationTypeFlag {
				enabled := stickyFeature.Enabled
				evaluation = Evaluation{
					Type:          options.Type,
					FeatureKey:    options.FeatureKey,
					Reason:        EvaluationReasonSticky,
					StickyFeature: &stickyFeature,
					Enabled:       &enabled,
				}

				options.diagnosticReporter.debugEvaluation("using sticky feature", evaluation)

				return evaluation
			}

			// variation
			if options.Type == EvaluationTypeVariation && stickyFeature.Variation != nil {
				variationValue := *stickyFeature.Variation
				evaluation = Evaluation{
					Type:           options.Type,
					FeatureKey:     options.FeatureKey,
					Reason:         EvaluationReasonSticky,
					StickyFeature:  &stickyFeature,
					VariationValue: &variationValue,
				}

				options.diagnosticReporter.debugEvaluation("using sticky variation", evaluation)

				return evaluation
			}

			// variable
			if options.Type == EvaluationTypeVariable && options.VariableKey != nil && stickyFeature.Variables != nil {
				if variableValue, exists := stickyFeature.Variables[*options.VariableKey]; exists {
					evaluation = Evaluation{
						Type:          options.Type,
						FeatureKey:    options.FeatureKey,
						Reason:        EvaluationReasonSticky,
						StickyFeature: &stickyFeature,
						VariableKey:   options.VariableKey,
						VariableValue: variableValue,
					}
					evaluation.variableValueSet = true

					options.diagnosticReporter.debugEvaluation("using sticky variable", evaluation)

					return evaluation
				}
			}
		}
	}

	// variableSchema
	var variableSchema *VariableSchema

	if options.VariableKey != nil {
		if feature.VariablesSchema != nil {
			if schema, exists := feature.VariablesSchema[*options.VariableKey]; exists {
				variableSchema = &schema
			}
		}

		// variable schema not found
		if variableSchema == nil {
			evaluation = Evaluation{
				Type:        options.Type,
				FeatureKey:  options.FeatureKey,
				Reason:      EvaluationReasonVariableNotFound,
				VariableKey: options.VariableKey,
			}

			options.diagnosticReporter.Warn("variable schema not found", logDetails{
				"evaluation": evaluation,
			})

			return evaluation
		}

		if variableSchema.Deprecated != nil && *variableSchema.Deprecated {
			options.diagnosticReporter.Warn("variable is deprecated", logDetails{
				"featureKey":  options.FeatureKey,
				"variableKey": *options.VariableKey,
			})
		}
	}

	// variation: no variations
	if options.Type == EvaluationTypeVariation && (feature.Variations == nil || len(feature.Variations) == 0) {
		evaluation = Evaluation{
			Type:       options.Type,
			FeatureKey: options.FeatureKey,
			Reason:     EvaluationReasonNoVariations,
		}

		options.diagnosticReporter.Warn("no variations", logDetails{
			"evaluation": evaluation,
		})

		return evaluation
	}

	/**
	 * Forced
	 */
	forceResult := matchedForce(feature, options.evaluateDependencies)

	if forceResult.Force != nil {
		force := forceResult.Force
		forceIndex := forceResult.ForceIndex

		// flag
		if options.Type == EvaluationTypeFlag && force.Enabled != nil {
			evaluation = Evaluation{
				Type:       options.Type,
				FeatureKey: options.FeatureKey,
				Reason:     EvaluationReasonForced,
				ForceIndex: forceIndex,
				Force:      force,
				Enabled:    force.Enabled,
			}

			options.diagnosticReporter.debugEvaluation("forced enabled found", evaluation)

			return evaluation
		}

		// variation
		if options.Type == EvaluationTypeVariation && force.Variation != nil && feature.Variations != nil {
			for _, variation := range feature.Variations {
				if variation.Value == *force.Variation {
					evaluation = Evaluation{
						Type:           options.Type,
						FeatureKey:     options.FeatureKey,
						Reason:         EvaluationReasonForced,
						ForceIndex:     forceIndex,
						Force:          force,
						Variation:      &variation,
						VariationValue: &variation.Value,
					}

					options.diagnosticReporter.debugEvaluation("forced variation found", evaluation)

					return evaluation
				}
			}
		}

		// variable
		if options.VariableKey != nil && force.Variables != nil {
			if variableValue, exists := force.Variables[string(*options.VariableKey)]; exists {
				evaluation = Evaluation{
					Type:           options.Type,
					FeatureKey:     options.FeatureKey,
					Reason:         EvaluationReasonForced,
					ForceIndex:     forceIndex,
					Force:          force,
					VariableKey:    options.VariableKey,
					VariableSchema: variableSchema,
					VariableValue:  variableValue,
				}
				evaluation.variableValueSet = true

				options.diagnosticReporter.debugEvaluation("forced variable", evaluation)

				return evaluation
			}
		}
	}

	if options.Type == EvaluationTypeFlag && feature.Conditions != nil && !conditionsAreMatched(feature.Conditions, options.evaluateDependencies) {
		evaluation = Evaluation{Type: options.Type, FeatureKey: options.FeatureKey, Reason: EvaluationReasonConditionsUnmet, Enabled: &[]bool{false}[0], Conditions: feature.Conditions}
		options.diagnosticReporter.debugEvaluation("root conditions did not match", evaluation)
		return evaluation
	}

	/**
	 * Bucketing
	 */
	// bucketKey
	bucketKey := getBucketKey(getBucketKeyOptions{
		FeatureKey:         options.FeatureKey,
		BucketBy:           feature.BucketBy,
		Context:            options.Context,
		diagnosticReporter: options.diagnosticReporter,
	})

	for _, module := range options.modulesManager.GetAll() {
		if module.BucketKey != nil {
			bucketKey = module.BucketKey(ConfigureBucketKeyOptions{
				FeatureKey: options.FeatureKey,
				Context:    options.Context,
				BucketBy:   feature.BucketBy,
				BucketKey:  bucketKey,
			})
		}
	}

	// bucketValue
	bucketValue := getBucketedNumber(bucketKey)

	for _, module := range options.modulesManager.GetAll() {
		if module.BucketValue != nil {
			bucketValue = module.BucketValue(ConfigureBucketValueOptions{
				FeatureKey:  options.FeatureKey,
				BucketKey:   bucketKey,
				Context:     options.Context,
				BucketValue: bucketValue,
			})
		}
	}

	var matchedTraffic *Traffic
	var matchedAllocation *Allocation

	if options.Type != EvaluationTypeFlag {
		matchedTraffic = matchedTrafficForEvaluation(feature.Traffic, options.evaluateDependencies)

		if matchedTraffic != nil {
			matchedAllocation = options.instanceEvaluationDataProvider.GetMatchedAllocation(matchedTraffic, bucketValue)
		}
	} else {
		matchedTraffic = matchedTrafficForEvaluation(feature.Traffic, options.evaluateDependencies)
	}

	if matchedTraffic != nil {
		// percentage: 0
		if matchedTraffic.Percentage == 0 {
			evaluation = Evaluation{
				Type:        options.Type,
				FeatureKey:  options.FeatureKey,
				Reason:      EvaluationReasonRule,
				BucketKey:   &bucketKey,
				BucketValue: &bucketValue,
				RuleKey:     &matchedTraffic.Key,
				Traffic:     matchedTraffic,
				Enabled:     &[]bool{false}[0],
			}

			options.diagnosticReporter.debugEvaluation("matched rule with 0 percentage", evaluation)

			return evaluation
		}

		// flag
		if options.Type == EvaluationTypeFlag {
			// flag: override from rule
			if matchedTraffic.Enabled != nil {
				evaluation = Evaluation{
					Type:        options.Type,
					FeatureKey:  options.FeatureKey,
					Reason:      EvaluationReasonRule,
					BucketKey:   &bucketKey,
					BucketValue: &bucketValue,
					RuleKey:     &matchedTraffic.Key,
					Traffic:     matchedTraffic,
					Enabled:     matchedTraffic.Enabled,
				}

				options.diagnosticReporter.debugEvaluation("override from rule", evaluation)

				return evaluation
			}

			// treated as enabled because of matched traffic
			if bucketValue <= matchedTraffic.Percentage {
				evaluation = Evaluation{
					Type:        options.Type,
					FeatureKey:  options.FeatureKey,
					Reason:      EvaluationReasonRule,
					BucketKey:   &bucketKey,
					BucketValue: &bucketValue,
					RuleKey:     &matchedTraffic.Key,
					Traffic:     matchedTraffic,
					Enabled:     &[]bool{true}[0],
				}

				options.diagnosticReporter.debugEvaluation("matched traffic", evaluation)

				return evaluation
			}
		}

		// variation
		if options.Type == EvaluationTypeVariation && feature.Variations != nil {
			// override from rule
			if matchedTraffic.Variation != nil {
				for _, variation := range feature.Variations {
					if variation.Value == *matchedTraffic.Variation {
						evaluation = Evaluation{
							Type:           options.Type,
							FeatureKey:     options.FeatureKey,
							Reason:         EvaluationReasonRule,
							BucketKey:      &bucketKey,
							BucketValue:    &bucketValue,
							RuleKey:        &matchedTraffic.Key,
							Traffic:        matchedTraffic,
							Variation:      &variation,
							VariationValue: &variation.Value,
						}

						options.diagnosticReporter.debugEvaluation("override from rule", evaluation)

						return evaluation
					}
				}
			}

			// Handle variationWeights
			if matchedTraffic.VariationWeights != nil && len(matchedTraffic.VariationWeights) > 0 {
				// Create custom allocation based on variationWeights
				totalWeight := 0
				for _, weight := range matchedTraffic.VariationWeights {
					totalWeight += int(weight)
				}

				if totalWeight > 0 {
					// Calculate which variation the bucket value falls into
					currentWeight := 0

					// Sort variation weights to ensure consistent processing order
					// This matches TypeScript's deterministic object property order
					type variationWeight struct {
						value  VariationValue
						weight int
					}
					var sortedWeights []variationWeight
					for variationValue, weight := range matchedTraffic.VariationWeights {
						sortedWeights = append(sortedWeights, variationWeight{
							value:  variationValue,
							weight: int(weight),
						})
					}

					// Sort by variation value to ensure consistent order
					sort.Slice(sortedWeights, func(i, j int) bool {
						return string(sortedWeights[i].value) < string(sortedWeights[j].value)
					})

					for _, vw := range sortedWeights {
						weightInt := vw.weight
						// Convert percentage to bucket range (0-100000)
						startRange := currentWeight * 100000 / totalWeight
						endRange := (currentWeight + weightInt) * 100000 / totalWeight

						if options.diagnosticReporter.receivesDebug() {
							options.diagnosticReporter.Debug("checking variation weight range", logDetails{
								"variationValue": vw.value,
								"weight":         weightInt,
								"startRange":     startRange,
								"endRange":       endRange,
								"bucketValue":    bucketValue,
								"totalWeight":    totalWeight,
							})
						}

						if bucketValue >= startRange && bucketValue < endRange {
							// Find the variation object
							for _, variation := range feature.Variations {
								if variation.Value == vw.value {
									evaluation = Evaluation{
										Type:           options.Type,
										FeatureKey:     options.FeatureKey,
										Reason:         EvaluationReasonAllocated,
										BucketKey:      &bucketKey,
										BucketValue:    &bucketValue,
										RuleKey:        &matchedTraffic.Key,
										Traffic:        matchedTraffic,
										Variation:      &variation,
										VariationValue: &variation.Value,
									}

									options.diagnosticReporter.debugEvaluation("allocated variation with custom weights", evaluation)

									return evaluation
								}
							}
						}
						currentWeight += weightInt
					}
				}
			}

			// regular allocation
			if matchedAllocation != nil && matchedAllocation.Variation != "" {
				for _, variation := range feature.Variations {
					if variation.Value == matchedAllocation.Variation {
						evaluation = Evaluation{
							Type:           options.Type,
							FeatureKey:     options.FeatureKey,
							Reason:         EvaluationReasonAllocated,
							BucketKey:      &bucketKey,
							BucketValue:    &bucketValue,
							RuleKey:        &matchedTraffic.Key,
							Traffic:        matchedTraffic,
							Variation:      &variation,
							VariationValue: &variation.Value,
						}

						options.diagnosticReporter.debugEvaluation("allocated variation", evaluation)

						return evaluation
					}
				}
			}
		}
	}

	// variable
	if options.Type == EvaluationTypeVariable && options.VariableKey != nil {
		// Check if variableSchema is available
		if variableSchema == nil {
			evaluation = Evaluation{
				Type:        options.Type,
				FeatureKey:  options.FeatureKey,
				Reason:      EvaluationReasonVariableNotFound,
				VariableKey: options.VariableKey,
				BucketKey:   &bucketKey,
				BucketValue: &bucketValue,
			}

			options.diagnosticReporter.debugEvaluation("variable schema not found", evaluation)

			return evaluation
		}

		// override from rule
		if matchedTraffic != nil {
			if matchedTraffic.VariableOverrides != nil {
				if overrides, exists := matchedTraffic.VariableOverrides[*options.VariableKey]; exists {
					for index, override := range overrides {
						if variableOverrideIsMatched(override, options.evaluateDependencies) {
							overrideIndex := index
							evaluation = Evaluation{
								Type:                  options.Type,
								FeatureKey:            options.FeatureKey,
								Reason:                EvaluationReasonVariableOverrideRule,
								BucketKey:             &bucketKey,
								BucketValue:           &bucketValue,
								RuleKey:               &matchedTraffic.Key,
								Traffic:               matchedTraffic,
								VariableKey:           options.VariableKey,
								VariableSchema:        variableSchema,
								VariableValue:         override.Value,
								VariableOverrideIndex: &overrideIndex,
								VariableOverrideKey:   override.Key,
								VariableOverridePath:  override.KeyPath,
							}
							evaluation.variableValueSet = true

							options.diagnosticReporter.debugEvaluation("variable override from rule", evaluation)

							return evaluation
						}
					}
				}
			}

			if matchedTraffic.Variables != nil {
				if variableValue, exists := matchedTraffic.Variables[string(*options.VariableKey)]; exists {
					evaluation = Evaluation{
						Type:           options.Type,
						FeatureKey:     options.FeatureKey,
						Reason:         EvaluationReasonRule,
						BucketKey:      &bucketKey,
						BucketValue:    &bucketValue,
						RuleKey:        &matchedTraffic.Key,
						Traffic:        matchedTraffic,
						VariableKey:    options.VariableKey,
						VariableSchema: variableSchema,
						VariableValue:  variableValue,
					}
					evaluation.variableValueSet = true

					options.diagnosticReporter.debugEvaluation("override from rule", evaluation)

					return evaluation
				}
			}
		}

		// check variations
		var variationValue *VariationValue

		if forceResult.Force != nil && forceResult.Force.Variation != nil {
			variationValue = forceResult.Force.Variation
		} else if matchedTraffic != nil && matchedTraffic.Variation != nil {
			variationValue = matchedTraffic.Variation
		} else if matchedAllocation != nil && matchedAllocation.Variation != "" {
			variationValue = &matchedAllocation.Variation
		}

		if variationValue != nil && feature.Variations != nil {
			for _, variation := range feature.Variations {
				if variation.Value == *variationValue {
					if variation.VariableOverrides != nil {
						if overrides, exists := variation.VariableOverrides[*options.VariableKey]; exists {
							for index, override := range overrides {
								if variableOverrideIsMatched(override, options.evaluateDependencies) {
									overrideIndex := index
									evaluation = Evaluation{
										Type:        options.Type,
										FeatureKey:  options.FeatureKey,
										Reason:      EvaluationReasonVariableOverrideVariation,
										BucketKey:   &bucketKey,
										BucketValue: &bucketValue,
										RuleKey: func() *RuleKey {
											if matchedTraffic != nil {
												return &matchedTraffic.Key
											}
											return nil
										}(),
										Traffic:               matchedTraffic,
										VariableKey:           options.VariableKey,
										VariableSchema:        variableSchema,
										VariableValue:         override.Value,
										VariableOverrideIndex: &overrideIndex,
										VariableOverrideKey:   override.Key,
										VariableOverridePath:  override.KeyPath,
									}
									evaluation.variableValueSet = true

									options.diagnosticReporter.debugEvaluation("variable override from variation", evaluation)

									return evaluation
								}
							}
						}
					}

					if variation.Variables != nil {
						if variableValue, exists := variation.Variables[*options.VariableKey]; exists {
							evaluation = Evaluation{
								Type:        options.Type,
								FeatureKey:  options.FeatureKey,
								Reason:      EvaluationReasonAllocated,
								BucketKey:   &bucketKey,
								BucketValue: &bucketValue,
								RuleKey: func() *RuleKey {
									if matchedTraffic != nil {
										return &matchedTraffic.Key
									}
									return nil
								}(),
								Traffic:        matchedTraffic,
								VariableKey:    options.VariableKey,
								VariableSchema: variableSchema,
								VariableValue:  variableValue,
							}
							evaluation.variableValueSet = true

							options.diagnosticReporter.debugEvaluation("allocated variable", evaluation)

							return evaluation
						}
					}
				}
			}
		}

		// Check for default value from variable schema
		if variableSchema.defaultValueSet {
			evaluation = Evaluation{
				Type:           options.Type,
				FeatureKey:     options.FeatureKey,
				Reason:         EvaluationReasonVariableDefault,
				BucketKey:      &bucketKey,
				BucketValue:    &bucketValue,
				VariableKey:    options.VariableKey,
				VariableSchema: variableSchema,
				VariableValue:  variableSchema.DefaultValue,
			}
			evaluation.variableValueSet = variableSchema.defaultValueSet

			options.diagnosticReporter.debugEvaluation("using default value", evaluation)

			return evaluation
		}

		// Variable not found
		evaluation = Evaluation{
			Type:        options.Type,
			FeatureKey:  options.FeatureKey,
			Reason:      EvaluationReasonVariableNotFound,
			VariableKey: options.VariableKey,
			BucketKey:   &bucketKey,
			BucketValue: &bucketValue,
		}

		options.diagnosticReporter.debugEvaluation("variable not found", evaluation)

		return evaluation
	}

	/**
	 * Nothing matched
	 */
	if options.Type == EvaluationTypeVariation {
		evaluation = Evaluation{
			Type:        options.Type,
			FeatureKey:  options.FeatureKey,
			Reason:      EvaluationReasonNoMatch,
			BucketKey:   &bucketKey,
			BucketValue: &bucketValue,
		}

		options.diagnosticReporter.debugEvaluation("no matched variation", evaluation)

		return evaluation
	}

	if options.Type == EvaluationTypeVariable {
		if variableSchema != nil {
			evaluation = Evaluation{
				Type:           options.Type,
				FeatureKey:     options.FeatureKey,
				Reason:         EvaluationReasonVariableDefault,
				BucketKey:      &bucketKey,
				BucketValue:    &bucketValue,
				VariableKey:    options.VariableKey,
				VariableSchema: variableSchema,
				VariableValue:  variableSchema.DefaultValue,
			}
			evaluation.variableValueSet = variableSchema.defaultValueSet

			options.diagnosticReporter.debugEvaluation("using default value", evaluation)

			return evaluation
		}

		evaluation = Evaluation{
			Type:        options.Type,
			FeatureKey:  options.FeatureKey,
			Reason:      EvaluationReasonVariableNotFound,
			VariableKey: options.VariableKey,
			BucketKey:   &bucketKey,
			BucketValue: &bucketValue,
		}

		options.diagnosticReporter.debugEvaluation("variable not found", evaluation)

		return evaluation
	}

	evaluation = Evaluation{
		Type:        options.Type,
		FeatureKey:  options.FeatureKey,
		Reason:      EvaluationReasonNoMatch,
		BucketKey:   &bucketKey,
		BucketValue: &bucketValue,
		Enabled:     &[]bool{false}[0],
	}

	options.diagnosticReporter.debugEvaluation("nothing matched", evaluation)

	return evaluation
}
