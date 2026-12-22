package featurevisor

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// childOptions contains options for creating a child instance
type childOptions struct {
	Parent          *Featurevisor
	Context         Context
	StickyFeatures  *StickyFeatures
	StickyVariables *StickyVariables
}

type childParentSubscription struct {
	id          uint64
	unsubscribe Unsubscribe
}

// FeaturevisorChild represents a child Featurevisor instance
type FeaturevisorChild struct {
	stateMu             sync.RWMutex
	parent              *Featurevisor
	context             Context
	stickyFeatures      *StickyFeatures
	stickyVariables     *StickyVariables
	emitter             *emitter
	parentSubscriptions []childParentSubscription
	nextSubscriptionID  uint64
	stateGeneration     atomic.Uint64
}

// newFeaturevisorChild creates a new child instance.
func newFeaturevisorChild(options childOptions) *FeaturevisorChild {
	return &FeaturevisorChild{
		parent:          options.Parent,
		context:         options.Context,
		stickyFeatures:  options.StickyFeatures,
		stickyVariables: options.StickyVariables,
		emitter:         newEmitter(),
	}
}

// On adds an event listener
func (c *FeaturevisorChild) On(eventName EventName, callback EventCallback) Unsubscribe {
	if eventName == EventNameContextSet || eventName == EventNameStickyFeaturesSet || eventName == EventNameStickyVariablesSet {
		return c.emitter.On(eventName, callback)
	}

	parentUnsubscribe := c.parent.On(eventName, callback)
	active := true
	c.nextSubscriptionID++
	subscriptionID := c.nextSubscriptionID
	var unsubscribe Unsubscribe
	unsubscribe = func() {
		if !active {
			return
		}
		active = false
		parentUnsubscribe()
		for index, subscription := range c.parentSubscriptions {
			if subscription.id == subscriptionID {
				c.parentSubscriptions = append(c.parentSubscriptions[:index], c.parentSubscriptions[index+1:]...)
				break
			}
		}
	}
	c.parentSubscriptions = append(c.parentSubscriptions, childParentSubscription{
		id:          subscriptionID,
		unsubscribe: unsubscribe,
	})
	return unsubscribe
}

// SetStickyFeatures sets sticky feature evaluations on the child.
func (c *FeaturevisorChild) SetStickyFeatures(sticky StickyFeatures, replace ...bool) {
	c.stateMu.Lock()
	replaceValue := len(replace) > 0 && replace[0]
	previousStickyFeatures := StickyFeatures{}
	if c.stickyFeatures != nil {
		previousStickyFeatures = *c.stickyFeatures
	}
	if replaceValue {
		next := StickyFeatures{}
		for key, value := range sticky {
			next[key] = value
		}
		c.stickyFeatures = &next
	} else {
		newSticky := StickyFeatures{}
		if c.stickyFeatures != nil {
			for key, value := range *c.stickyFeatures {
				newSticky[key] = value
			}
		}
		for key, value := range sticky {
			newSticky[key] = value
		}
		c.stickyFeatures = &newSticky
	}
	c.stateGeneration.Add(1)
	params := getParamsForStickyFeaturesSetEvent(previousStickyFeatures, *c.stickyFeatures, replaceValue)
	c.stateMu.Unlock()
	c.emitter.Trigger(EventNameStickyFeaturesSet, EventDetails(params))
}

// SetStickyVariables sets sticky global variable values on the child.
func (c *FeaturevisorChild) SetStickyVariables(sticky StickyVariables, replace ...bool) {
	c.stateMu.Lock()
	replaceValue := len(replace) > 0 && replace[0]
	next := StickyVariables{}
	if !replaceValue && c.stickyVariables != nil {
		for key, value := range *c.stickyVariables {
			next[key] = value
		}
	}
	for key, value := range sticky {
		next[key] = value
	}
	c.stickyVariables = &next
	c.stateGeneration.Add(1)
	c.stateMu.Unlock()
	c.emitter.Trigger(EventNameStickyVariablesSet, EventDetails{"variables": mapKeys(next), "replaced": replaceValue})
}

// Close closes child instance listeners
func (c *FeaturevisorChild) Close() {
	for _, subscription := range append([]childParentSubscription{}, c.parentSubscriptions...) {
		subscription.unsubscribe()
	}
	c.parentSubscriptions = nil
	c.stateGeneration.Add(1)
	c.emitter.ClearAll()
}

// SetContext sets the context
func (c *FeaturevisorChild) SetContext(context Context, replace ...bool) {
	c.stateMu.Lock()
	replaceValue := false
	if len(replace) > 0 {
		replaceValue = replace[0]
	}

	// Only a listener reads the changed keys, so only then are they worked out.
	var keys []string
	wantsKeys := c.emitter.HasListeners(EventNameContextSet)
	if replaceValue {
		next := copyContext(context)
		if wantsKeys {
			keys = changedContextKeys(c.context, next, false)
		}
		c.context = next
	} else {
		if wantsKeys {
			keys = changedContextKeys(c.context, context, true)
		}
		for key, value := range context {
			c.context[key] = value
		}
	}
	c.stateGeneration.Add(1)
	updatedContext := copyContext(c.context)
	c.stateMu.Unlock()

	details := EventDetails{
		"context":  updatedContext,
		"replaced": replaceValue,
	}
	if wantsKeys {
		details["keys"] = keys
	}
	c.emitter.Trigger(EventNameContextSet, details)
}

// GetContext returns the context
func (c *FeaturevisorChild) GetContext(context Context) Context {
	c.stateMu.RLock()
	merged := Context{}
	for key, value := range c.context {
		merged[key] = value
	}
	c.stateMu.RUnlock()
	for key, value := range context {
		merged[key] = value
	}

	return c.parent.GetContext(merged)
}

// getEvaluationDependencies gets evaluation dependencies
func (c *FeaturevisorChild) getEvaluationDependencies(context Context, options OverrideOptions) evaluateDependencies {
	storedContext := c.GetContext(nil)
	effectiveContext := copyContext(storedContext)
	for key, value := range context {
		effectiveContext[key] = value
	}
	c.stateMu.RLock()
	var stickyFeatures *StickyFeatures
	if options.stickyFeatures != nil {
		stickyFeatures = options.stickyFeatures
	} else {
		stickyFeatures = c.stickyFeatures
	}

	dependencies := evaluateDependencies{
		Context:                        effectiveContext,
		diagnosticReporter:             c.parent.diagnostics,
		modulesManager:                 c.parent.modulesManager,
		instanceEvaluationDataProvider: c.parent.dataProvider(),
		stickyFeatures:                 stickyFeatures,
		stickyVariables: func() *StickyVariables {
			if options.stickyVariables != nil {
				return options.stickyVariables
			}
			return c.stickyVariables
		}(),
		DefaultVariationValue:   options.DefaultVariationValue,
		DefaultVariableValue:    options.DefaultVariableValue,
		DefaultVariableValueSet: options.DefaultVariableValueSet,
		bulk:                    options.bulk,
	}
	c.stateMu.RUnlock()
	source := &childSource{c: c, context: context, options: options}
	dependencies.storedContextSnapshot = copyContext(storedContext)
	dependencies.seenStateVersion = source.version()
	dependencies.source = source
	return dependencies
}

func mapKeys(values StickyVariables) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

// EvaluateGlobalVariable evaluates an independently defined variable on the child.
func (c *FeaturevisorChild) EvaluateGlobalVariable(variableKey string, args ...interface{}) Evaluation {
	context, options := parseEvaluationArgs(args)
	key := VariableKey(variableKey)
	return evaluateWithModules(EvaluateOptions{evaluateParams: evaluateParams{Type: EvaluationTypeVariable, VariableKey: &key, GlobalVariable: true}, evaluateDependencies: c.getEvaluationDependencies(context, options)})
}

// GetGlobalVariable gets an independently defined variable on the child.
func (c *FeaturevisorChild) GetGlobalVariable(variableKey string, args ...interface{}) VariableValue {
	return normalizedGetterValue(c.EvaluateGlobalVariable(variableKey, args...), c.parent.diagnostics)
}

func (c *FeaturevisorChild) GetGlobalVariableBoolean(variableKey string, args ...interface{}) *bool {
	value, ok := c.GetGlobalVariable(variableKey, args...).(bool)
	if !ok {
		return nil
	}
	return &value
}
func (c *FeaturevisorChild) GetGlobalVariableString(variableKey string, args ...interface{}) *string {
	value, ok := c.GetGlobalVariable(variableKey, args...).(string)
	if !ok {
		return nil
	}
	return &value
}
func (c *FeaturevisorChild) GetGlobalVariableInteger(variableKey string, args ...interface{}) *int {
	value := c.GetGlobalVariable(variableKey, args...)
	if number, ok := value.(float64); ok {
		result := int(number)
		return &result
	}
	if number, ok := value.(int); ok {
		return &number
	}
	return nil
}
func (c *FeaturevisorChild) GetGlobalVariableDouble(variableKey string, args ...interface{}) *float64 {
	value, ok := c.GetGlobalVariable(variableKey, args...).(float64)
	if !ok {
		return nil
	}
	return &value
}
func (c *FeaturevisorChild) GetGlobalVariableArray(variableKey string, args ...interface{}) []string {
	value := c.GetGlobalVariable(variableKey, args...)
	if result, ok := value.([]string); ok {
		return result
	}
	if values, ok := value.([]interface{}); ok {
		result := make([]string, 0, len(values))
		for _, item := range values {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	}
	return nil
}
func (c *FeaturevisorChild) GetGlobalVariableObject(variableKey string, args ...interface{}) map[string]interface{} {
	value, _ := c.GetGlobalVariable(variableKey, args...).(map[string]interface{})
	return value
}
func (c *FeaturevisorChild) GetGlobalVariableJSON(variableKey string, args ...interface{}) interface{} {
	return c.GetGlobalVariable(variableKey, args...)
}

// GetGlobalVariableArrayInto decodes an array global variable into out.
func (c *FeaturevisorChild) GetGlobalVariableArrayInto(variableKey string, args ...interface{}) error {
	context, options, out, err := parseVariableIntoArgs(args...)
	if err != nil {
		return err
	}
	value := c.GetGlobalVariable(variableKey, context, options)
	if value == nil {
		return fmt.Errorf("global variable %q is unavailable", variableKey)
	}
	return decodeInto(value, out)
}

// GetGlobalVariableObjectInto decodes an object global variable into out.
func (c *FeaturevisorChild) GetGlobalVariableObjectInto(variableKey string, args ...interface{}) error {
	return c.GetGlobalVariableArrayInto(variableKey, args...)
}

// GetVariableEvaluations evaluates a global variable snapshot on the child.
func (c *FeaturevisorChild) GetVariableEvaluations(context Context, variableKeys []string, options OverrideOptions) EvaluatedVariables {
	result := EvaluatedVariables{}
	// Its reads are its own, which observers see as bulk.
	options.bulk = true
	keys := variableKeys
	if len(keys) == 0 {
		keys = c.parent.GetGlobalVariableKeys()
	}
	for _, key := range keys {
		result[key] = c.GetGlobalVariable(key, context, options)
	}
	return result
}

func (c *FeaturevisorChild) evaluateFlag(featureKey string, context Context, options OverrideOptions) Evaluation {
	return evaluateWithModules(EvaluateOptions{
		evaluateParams: evaluateParams{
			Type:       EvaluationTypeFlag,
			FeatureKey: FeatureKey(featureKey),
		},
		evaluateDependencies: c.getEvaluationDependencies(context, options),
	})
}

// EvaluateFlag evaluates a feature flag and returns its full evaluation details.
func (c *FeaturevisorChild) EvaluateFlag(featureKey string, args ...interface{}) Evaluation {
	contextValue := Context{}
	optionsValue := OverrideOptions{}
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	return c.evaluateFlag(featureKey, contextValue, optionsValue)
}

// IsEnabled checks if a feature is enabled
func (c *FeaturevisorChild) IsEnabled(featureKey string, args ...interface{}) bool {
	defer func() {
		if r := recover(); r != nil {
			c.parent.diagnostics.Error("isEnabled", logDetails{
				"featureKey": featureKey,
				"error":      r,
			})
		}
	}()

	// Default values
	contextValue := Context{}
	optionsValue := OverrideOptions{}

	// Parse variadic arguments
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	evaluation := c.evaluateFlag(featureKey, contextValue, optionsValue)

	if evaluation.Enabled != nil {
		return *evaluation.Enabled
	}

	return false
}

func (c *FeaturevisorChild) evaluateVariation(featureKey string, context Context, options OverrideOptions) Evaluation {
	return evaluateWithModules(EvaluateOptions{
		evaluateParams: evaluateParams{
			Type:       EvaluationTypeVariation,
			FeatureKey: FeatureKey(featureKey),
		},
		evaluateDependencies: c.getEvaluationDependencies(context, options),
	})
}

// EvaluateVariation evaluates a variation and returns its full evaluation details.
func (c *FeaturevisorChild) EvaluateVariation(featureKey string, args ...interface{}) Evaluation {
	contextValue := Context{}
	optionsValue := OverrideOptions{}
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	return c.evaluateVariation(featureKey, contextValue, optionsValue)
}

// GetVariation gets a feature variation
func (c *FeaturevisorChild) GetVariation(featureKey string, args ...interface{}) (result *string) {
	// Default values
	contextValue := Context{}
	optionsValue := OverrideOptions{}

	// Parse variadic arguments
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	defer func() {
		if r := recover(); r != nil {
			c.parent.diagnostics.Error("getVariation", logDetails{
				"featureKey": featureKey,
				"error":      r,
			})
			result = defaultVariationString(optionsValue.DefaultVariationValue)
		}
	}()

	evaluation := c.evaluateVariation(featureKey, contextValue, optionsValue)

	if evaluation.VariationValue != nil {
		// VariationValue is already a string type alias
		variationValue := string(*evaluation.VariationValue)
		return &variationValue
	}

	if evaluation.Variation != nil {
		// Variation.Value is already a VariationValue (string)
		variationValue := string(evaluation.Variation.Value)
		return &variationValue
	}

	return nil
}

func (c *FeaturevisorChild) evaluateVariable(featureKey string, variableKey VariableKey, context Context, options OverrideOptions) Evaluation {
	return evaluateWithModules(EvaluateOptions{
		evaluateParams: evaluateParams{
			Type:        EvaluationTypeVariable,
			FeatureKey:  FeatureKey(featureKey),
			VariableKey: &variableKey,
		},
		evaluateDependencies: c.getEvaluationDependencies(context, options),
	})
}

// EvaluateVariable evaluates a variable and returns its full evaluation details.
func (c *FeaturevisorChild) EvaluateVariable(featureKey string, variableKey string, args ...interface{}) Evaluation {
	contextValue := Context{}
	optionsValue := OverrideOptions{}
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	return c.evaluateVariable(featureKey, VariableKey(variableKey), contextValue, optionsValue)
}

// GetVariable gets a feature variable
func (c *FeaturevisorChild) GetVariable(featureKey string, variableKey string, args ...interface{}) (result VariableValue) {
	// Default values
	contextValue := Context{}
	optionsValue := OverrideOptions{}

	// Parse variadic arguments
	for _, arg := range args {
		switch v := arg.(type) {
		case Context:
			contextValue = v
		case OverrideOptions:
			optionsValue = v
		}
	}

	defer func() {
		if r := recover(); r != nil {
			c.parent.diagnostics.Error("getVariable failed", logDetails{
				"featureKey":  featureKey,
				"variableKey": variableKey,
				"error":       r,
			})
			result = defaultVariableResult(optionsValue)
		}
	}()

	evaluation := c.evaluateVariable(featureKey, VariableKey(variableKey), contextValue, optionsValue)

	if evaluation.variableValueSet || evaluation.VariableValue != nil {
		return normalizedGetterValue(evaluation, c.parent.diagnostics)
	}

	return nil
}

// GetVariableBoolean gets a boolean variable
func (c *FeaturevisorChild) GetVariableBoolean(featureKey string, variableKey string, args ...interface{}) *bool {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	typedValue := getValueByType(value, "boolean")
	if boolValue, ok := typedValue.(bool); ok {
		return &boolValue
	}

	return nil
}

// GetVariableString gets a string variable
func (c *FeaturevisorChild) GetVariableString(featureKey string, variableKey string, args ...interface{}) *string {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	typedValue := getValueByType(value, "string")
	if stringValue, ok := typedValue.(string); ok {
		return &stringValue
	}

	return nil
}

// GetVariableInteger gets an integer variable
func (c *FeaturevisorChild) GetVariableInteger(featureKey string, variableKey string, args ...interface{}) *int {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	typedValue := getValueByType(value, "integer")
	if intValue, ok := typedValue.(int); ok {
		return &intValue
	}

	return nil
}

// GetVariableDouble gets a double variable
func (c *FeaturevisorChild) GetVariableDouble(featureKey string, variableKey string, args ...interface{}) *float64 {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	typedValue := getValueByType(value, "double")
	if floatValue, ok := typedValue.(float64); ok {
		return &floatValue
	}

	return nil
}

// GetVariableArray gets an array variable
func (c *FeaturevisorChild) GetVariableArray(featureKey string, variableKey string, args ...interface{}) []string {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	return toTypedArray[string](getValueByType(value, "array"))
}

// GetVariableObject gets an object variable
func (c *FeaturevisorChild) GetVariableObject(featureKey string, variableKey string, args ...interface{}) map[string]interface{} {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	typedValue := toTypedObject[map[string]interface{}](getValueByType(value, "object"))
	if typedValue == nil {
		return nil
	}

	return *typedValue
}

// GetVariableJSON gets a JSON variable
func (c *FeaturevisorChild) GetVariableJSON(featureKey string, variableKey string, args ...interface{}) interface{} {
	value := c.GetVariable(featureKey, variableKey, args...)
	if value == nil {
		return nil
	}

	return value
}

// GetVariableArrayInto decodes an array variable into the provided pointer output.
// Supported argument order (after featureKey, variableKey): out OR context, out OR context, options, out.
func (c *FeaturevisorChild) GetVariableArrayInto(featureKey string, variableKey string, args ...interface{}) error {
	context, options, out, err := parseVariableIntoArgs(args...)
	if err != nil {
		return err
	}

	value := c.GetVariable(featureKey, variableKey, context, options)
	if value == nil {
		return decodeInto(nil, out)
	}

	arrayValue := getValueByType(value, "array")
	if arrayValue == nil {
		return fmt.Errorf("variable %q is not an array", variableKey)
	}

	return decodeInto(arrayValue, out)
}

// GetVariableObjectInto decodes an object variable into the provided pointer output.
// Supported argument order (after featureKey, variableKey): out OR context, out OR context, options, out.
func (c *FeaturevisorChild) GetVariableObjectInto(featureKey string, variableKey string, args ...interface{}) error {
	context, options, out, err := parseVariableIntoArgs(args...)
	if err != nil {
		return err
	}

	value := c.GetVariable(featureKey, variableKey, context, options)
	if value == nil {
		return decodeInto(nil, out)
	}

	objectValue := getValueByType(value, "object")
	if objectValue == nil {
		return fmt.Errorf("variable %q is not an object", variableKey)
	}

	return decodeInto(objectValue, out)
}

// GetFeatureEvaluations evaluates a feature snapshot on the child.
func (c *FeaturevisorChild) GetFeatureEvaluations(context Context, featureKeys []string, options OverrideOptions) EvaluatedFeatures {
	result := EvaluatedFeatures{}
	// Its reads are its own, which observers see as bulk.
	options.bulk = true

	// The parent's datafile, read once through its lock, which SetDatafile replaces under it.
	provider := c.parent.dataProvider()
	keys := featureKeys
	if len(keys) == 0 {
		// Get all feature keys from parent
		allKeys := provider.GetFeatureKeys()
		keys = make([]string, len(allKeys))
		for j, key := range allKeys {
			keys[j] = string(key)
		}
	}

	for _, featureKey := range keys {
		// isEnabled
		evaluatedFeature := EvaluatedFeature{
			Enabled: c.IsEnabled(featureKey, context, options),
		}

		// variation
		if provider.HasVariations(FeatureKey(featureKey)) {
			variation := c.GetVariation(featureKey, context, options)
			if variation != nil {
				evaluatedFeature.Variation = variation
			}
		}

		// variables
		variableKeys := provider.GetVariableKeys(FeatureKey(featureKey))
		if len(variableKeys) > 0 {
			evaluatedFeature.Variables = make(map[VariableKey]VariableValue)
			for _, variableKey := range variableKeys {
				evaluatedFeature.Variables[variableKey] = c.GetVariable(
					featureKey,
					string(variableKey),
					context,
					options,
				)
			}
		}

		result[FeatureKey(featureKey)] = evaluatedFeature
	}

	return result
}

// childSource tells an evaluation whether its child's state, or its parent's, has changed since it began.
type childSource struct {
	c       *FeaturevisorChild
	context Context
	options OverrideOptions
}

func (s *childSource) version() uint64 {
	return s.c.parent.stateGeneration.Load()*0x9e3779b97f4a7c15 ^ s.c.stateGeneration.Load()
}

func (s *childSource) currentStickyVariables() *StickyVariables {
	if s.options.stickyVariables != nil {
		return s.options.stickyVariables
	}
	s.c.stateMu.RLock()
	defer s.c.stateMu.RUnlock()
	return s.c.stickyVariables
}

func (s *childSource) refresh(current *evaluateDependencies) {
	c, options := s.c, s.options
	nextVersion := s.version()
	if nextVersion == current.seenStateVersion {
		return
	}
	nextContext := c.GetContext(nil)
	c.stateMu.RLock()
	current.Context = mergeChangedStoredContext(current.Context, current.storedContextSnapshot, nextContext, s.context)
	current.storedContextSnapshot = copyContext(nextContext)
	if options.stickyFeatures == nil {
		current.stickyFeatures = c.stickyFeatures
	}
	if options.stickyVariables == nil {
		current.stickyVariables = c.stickyVariables
	}
	current.instanceEvaluationDataProvider = c.parent.dataProvider()
	current.seenStateVersion = nextVersion
	c.stateMu.RUnlock()
}
