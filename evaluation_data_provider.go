package featurevisor

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync"
)

// instanceEvaluationDataProviderOptions contains options for creating an evaluation data provider.
type instanceEvaluationDataProviderOptions struct {
	Datafile           DatafileContent
	diagnosticReporter *diagnosticReporter
}

// forceResult represents the result of a force lookup
type forceResult struct {
	Force      *Force `json:"force,omitempty"`
	ForceIndex *int   `json:"forceIndex,omitempty"`
}

// instanceEvaluationDataProvider provides functionality to read and query datafile content
type instanceEvaluationDataProvider struct {
	entityMu          sync.Mutex
	entities          [entityKinds]map[string]interface{}
	entitySlots       [entityKinds]map[string]*normalizedEntitySlot
	schemaVersion     string
	revision          string
	segments          map[SegmentKey]Segment
	features          map[FeatureKey]Feature
	variables         map[GlobalVariableKey]GlobalVariable
	diagnostics       *diagnosticReporter
	regexCache        map[string]*regexp.Regexp
	regexCacheMu      sync.RWMutex
	expressionCache   map[string]interface{}
	expressionCacheMu sync.RWMutex
	expressionCacheOn bool

	// featurevisorVersion is the release that built the datafile, which
	// condition_unsupported names.
	featurevisorVersion string
	// generation counts the datafiles an instance has set, this one's included,
	// so what is reported once per datafile, such as an observer that panics,
	// knows which one an evaluation read.
	generation uint64
	// What a package's conditions hold that this SDK does not know, by
	// conditions and reader names, and the constructs already reported, by entry.
	packageChecksMu sync.RWMutex
	packageChecks   map[packageCheckKey]packageCheck
	packageReports  map[packageReportKey]bool
}

// newInstanceEvaluationDataProvider creates an evaluation data provider.
func newInstanceEvaluationDataProvider(options instanceEvaluationDataProviderOptions) *instanceEvaluationDataProvider {
	return &instanceEvaluationDataProvider{
		schemaVersion:     options.Datafile.SchemaVersion,
		revision:          options.Datafile.Revision,
		segments:          options.Datafile.Segments,
		features:          options.Datafile.Features,
		variables:         options.Datafile.Variables,
		diagnostics:       options.diagnosticReporter,
		regexCache:        make(map[string]*regexp.Regexp),
		expressionCache:   make(map[string]interface{}),
		expressionCacheOn: true,

		featurevisorVersion: options.Datafile.FeaturevisorVersion,
	}
}

// AllConditionsAreMatched checks whether a condition tree matches the given context.
// It mirrors the JavaScript SDK's narrow root helper export without exposing the
// internal evaluation data provider implementation. It reads attributes only.
// Conditions holding a construct this SDK does not know never match, even under
// not, as in an evaluation, where a definition is checked once instead.
func AllConditionsAreMatched(conditions Condition, context Context) bool {
	if findUnsupportedCondition(conditions, nil) != "" {
		return false
	}
	reader := newInstanceEvaluationDataProvider(instanceEvaluationDataProviderOptions{
		Datafile: DatafileContent{
			SchemaVersion: "2",
			Revision:      "matcher",
			Segments:      make(map[SegmentKey]Segment),
			Features:      make(map[FeatureKey]Feature),
		},
		diagnosticReporter: newDiagnosticReporter(diagnosticReporterOptions{}),
	})

	return reader.AllConditionsAreMatched(conditions, context)
}

// GetRevision returns the revision of the datafile
func (d *instanceEvaluationDataProvider) GetRevision() string {
	return d.revision
}

// GetSchemaVersion returns the schema version of the datafile
func (d *instanceEvaluationDataProvider) GetSchemaVersion() string {
	return d.schemaVersion
}

// GetSegment returns a segment by its key
func (d *instanceEvaluationDataProvider) GetSegment(segmentKey SegmentKey) *Segment {
	segment, exists := d.segments[segmentKey]

	if !exists {
		return nil
	}

	segment = d.normalizedEntity(segmentEntity, segmentKey, segment).(*evaluationSegment).Segment
	if cloned, ok := cloneMemoValue(reflect.ValueOf(segment.Conditions), 0); ok && cloned.IsValid() {
		segment.Conditions = cloned.Interface()
	}

	return &segment
}

func (d *instanceEvaluationDataProvider) getSegmentForEvaluation(segmentKey SegmentKey) *evaluationSegment {
	segment, exists := d.segments[segmentKey]
	if !exists {
		return nil
	}
	return d.normalizedEntity(segmentEntity, segmentKey, segment).(*evaluationSegment)
}

// GetFeatureKeys returns all feature keys
func (d *instanceEvaluationDataProvider) GetFeatureKeys() []string {
	keys := make([]string, 0, len(d.features))
	for key := range d.features {
		keys = append(keys, string(key))
	}
	return keys
}

// GetFeature returns a feature by its key
func (d *instanceEvaluationDataProvider) GetFeature(featureKey FeatureKey) *Feature {
	feature := d.getFeatureForEvaluation(featureKey)
	if feature == nil {
		return nil
	}
	copy := *feature
	return &copy
}

func (d *instanceEvaluationDataProvider) getFeatureForEvaluation(featureKey FeatureKey) *Feature {
	d.entityMu.Lock()
	if cached, exists := d.entities[featureEntity][featureKey]; exists {
		d.entityMu.Unlock()
		return cached.(*Feature)
	}
	d.entityMu.Unlock()
	feature, exists := d.features[featureKey]
	if !exists {
		return nil
	}

	return d.normalizedEntity(featureEntity, featureKey, feature).(*Feature)
}

// GetGlobalVariableKeys returns all independently evaluated variable keys.
func (d *instanceEvaluationDataProvider) GetGlobalVariableKeys() []string {
	keys := make([]string, 0, len(d.variables))
	for key := range d.variables {
		keys = append(keys, string(key))
	}
	return keys
}

// GetGlobalVariable returns an independently evaluated variable definition.
func (d *instanceEvaluationDataProvider) GetGlobalVariable(variableKey GlobalVariableKey) *GlobalVariable {
	variable, exists := d.variables[variableKey]
	if !exists {
		return nil
	}
	variable = *d.normalizedEntity(variableEntity, variableKey, variable).(*GlobalVariable)
	return &variable
}

// GetVariableKeys returns the variable keys for a feature
func (d *instanceEvaluationDataProvider) GetVariableKeys(featureKey FeatureKey) []string {
	feature := d.GetFeature(featureKey)

	if feature == nil || feature.VariablesSchema == nil {
		return []string{}
	}

	keys := make([]string, 0, len(feature.VariablesSchema))
	for key := range feature.VariablesSchema {
		keys = append(keys, string(key))
	}
	return keys
}

// HasVariations checks if a feature has variations
func (d *instanceEvaluationDataProvider) HasVariations(featureKey FeatureKey) bool {
	feature := d.GetFeature(featureKey)

	if feature == nil {
		return false
	}

	return feature.Variations != nil && len(feature.Variations) > 0
}

func (d *instanceEvaluationDataProvider) getRegex(regexString string, regexFlags string) *regexp.Regexp {
	flags := regexFlags

	cacheKey := fmt.Sprintf("%s-%s", regexString, flags)

	d.regexCacheMu.RLock()
	cached := d.regexCache[cacheKey]
	d.regexCacheMu.RUnlock()
	if cached != nil {
		return cached
	}

	goFlags := ""
	for _, flag := range flags {
		switch flag {
		case 'i', 'm', 's':
			if !strings.ContainsRune(goFlags, flag) {
				goFlags += string(flag)
			}
		case 'g', 'u', 'y':
			// JavaScript-only state/unicode flags need no Go equivalent.
		default:
			panic(fmt.Sprintf("invalid regular expression flag: %c", flag))
		}
	}
	pattern := normalizePortableRegex(regexString, flags)
	if goFlags != "" {
		pattern = "(?" + goFlags + ")" + pattern
	}
	regex := regexp.MustCompile(pattern)
	d.regexCacheMu.Lock()
	if cached = d.regexCache[cacheKey]; cached != nil {
		d.regexCacheMu.Unlock()
		return cached
	}
	d.regexCache[cacheKey] = regex
	d.regexCacheMu.Unlock()

	return regex
}

// AllConditionsAreMatched checks if all conditions are matched given a context
func (d *instanceEvaluationDataProvider) AllConditionsAreMatched(conditions Condition, context Context) bool {
	// Add error handling wrapper like in TypeScript version
	defer func() {
		if r := recover(); r != nil {
			d.diagnostics.Warn("Error in condition matching", logDetails{
				"error":     r,
				"condition": conditions,
				"context":   context,
			})
		}
	}()

	// Handle string conditions
	if conditionStr, ok := conditions.(string); ok {
		if conditionStr == "*" {
			return true
		}
		return false
	}

	// Handle plain conditions
	if plainCondition, ok := conditions.(PlainCondition); ok {
		getRegex := func(regexString string, regexFlags string) *regexp.Regexp {
			return d.getRegex(regexString, regexFlags)
		}

		matched := conditionIsMatched(plainCondition, context, getRegex)
		return matched
	}

	// Handle conditions from JSON unmarshaling (map[string]interface{})
	if conditionMap, ok := conditions.(map[string]interface{}); ok {

		// Check if it's a plain condition
		if attribute, ok := conditionMap["attribute"].(string); ok {
			if operator, ok := conditionMap["operator"].(string); ok {
				// Two attributes compared. Only an attribute is read from the context alone.
				if from, found := conditionMap["valueFrom"]; found {
					source, _ := from.(map[string]interface{})
					other, isAttribute := source["attribute"].(string)
					if !isAttribute {
						return false
					}
					value, present := readContext(context, attribute)
					if !present {
						return false
					}
					read, readPresent := readContext(context, other)
					return readsAreMatched(value, present, read, readPresent, Operator(operator))
				}
				// Handle operators that don't have a value.
				if operator == "exists" || operator == "notExists" || operator == "isNull" || operator == "notNull" || operator == "empty" || operator == "notEmpty" {
					plainCondition := PlainCondition{
						Attribute: AttributeKey(attribute),
						Operator:  Operator(operator),
						Value:     nil, // exists/notExists don't have values
					}
					getRegex := func(regexString string, regexFlags string) *regexp.Regexp {
						return d.getRegex(regexString, regexFlags)
					}

					matched := conditionIsMatched(plainCondition, context, getRegex)
					return matched
				}

				// Handle operators that have a value
				if value, ok := conditionMap["value"]; ok {
					conditionValue := ConditionValue(value)
					var regexFlags *string
					if flags, ok := conditionMap["regexFlags"].(string); ok {
						regexFlags = &flags
					}
					plainCondition := PlainCondition{
						Attribute:  AttributeKey(attribute),
						Operator:   Operator(operator),
						Value:      &conditionValue,
						RegexFlags: regexFlags,
					}
					getRegex := func(regexString string, regexFlags string) *regexp.Regexp {
						return d.getRegex(regexString, regexFlags)
					}

					// Add error handling like in TypeScript version
					matched := conditionIsMatched(plainCondition, context, getRegex)
					return matched
				}
			}
		}
		// Check if it's an and condition
		if andConditions, ok := conditionMap["and"].([]interface{}); ok {
			if len(andConditions) == 0 {
				return false
			}
			for _, condition := range andConditions {
				if !d.AllConditionsAreMatched(condition, context) {
					return false
				}
			}
			return true
		}
		// Check if it's an or condition
		if orConditions, ok := conditionMap["or"].([]interface{}); ok {
			for _, condition := range orConditions {
				if d.AllConditionsAreMatched(condition, context) {
					return true
				}
			}
			return false
		}
		// Check if it's a not condition
		if notCondition, ok := conditionMap["not"]; ok {
			if children, ok := conditionArray(notCondition); !ok || children.Len() == 0 {
				return false
			}
			return !d.AllConditionsAreMatched(notCondition, context)
		}
	}

	// Handle and conditions
	if andCondition, ok := conditions.(AndCondition); ok {
		if len(andCondition.And) == 0 {
			return false
		}
		for _, condition := range andCondition.And {
			if !d.AllConditionsAreMatched(condition, context) {
				return false
			}
		}
		return true
	}

	// Handle or conditions
	if orCondition, ok := conditions.(OrCondition); ok {
		for _, condition := range orCondition.Or {
			if d.AllConditionsAreMatched(condition, context) {
				return true
			}
		}
		return false
	}

	// Handle not conditions
	if notCondition, ok := conditions.(NotCondition); ok {
		if children, ok := conditionArray(notCondition.Not); !ok || children.Len() == 0 {
			return false
		}
		return !d.AllConditionsAreMatched(notCondition.Not, context)
	}

	// Handle array of conditions (from JSON unmarshaling)
	if conditionArray, ok := conditions.([]interface{}); ok {
		if len(conditionArray) == 0 {
			return false
		}
		for _, condition := range conditionArray {
			if !d.AllConditionsAreMatched(condition, context) {
				return false
			}
		}
		return true
	}

	// Handle array of conditions (typed)
	if conditionArray, ok := conditions.([]Condition); ok {
		if len(conditionArray) == 0 {
			return false
		}
		for _, condition := range conditionArray {
			if !d.AllConditionsAreMatched(condition, context) {
				return false
			}
		}
		return true
	}

	return false
}

// SegmentIsMatched checks if a segment is matched given a context
func (d *instanceEvaluationDataProvider) SegmentIsMatched(segment *Segment, context Context) bool {
	return d.AllConditionsAreMatched(segment.Conditions, context)
}

// AllSegmentsAreMatched checks if all segments are matched given a context
func (d *instanceEvaluationDataProvider) AllSegmentsAreMatched(groupSegments interface{}, context Context) bool {
	// Add error handling wrapper like in TypeScript version
	defer func() {
		if r := recover(); r != nil {
			d.diagnostics.Warn("Error in segment matching", logDetails{
				"error":         r,
				"groupSegments": groupSegments,
				"context":       context,
			})
		}
	}()
	// Handle wildcard
	if groupSegments == "*" {
		if d.diagnostics.receivesDebug() {
			d.diagnostics.Debug("matched wildcard segment", logDetails{
				"segments": groupSegments,
			})
		}
		return true
	}

	// Handle string segment
	if segmentKey, ok := groupSegments.(string); ok {
		segment := d.getSegmentForEvaluation(SegmentKey(segmentKey))
		if segment != nil {
			matched := d.SegmentIsMatched(&segment.Segment, context)
			if d.diagnostics.receivesDebug() {
				d.diagnostics.Debug("checked single segment", logDetails{
					"segment": segmentKey,
					"matched": matched,
				})
			}
			return matched
		}
		return false
	}

	// Handle and segments
	if andSegments, ok := groupSegments.(AndGroupSegment); ok {
		for _, groupSegment := range andSegments.And {
			if !d.AllSegmentsAreMatched(groupSegment, context) {
				return false
			}
		}
		return true
	}

	// Handle or segments
	if orSegments, ok := groupSegments.(OrGroupSegment); ok {
		for _, groupSegment := range orSegments.Or {
			if d.AllSegmentsAreMatched(groupSegment, context) {
				return true
			}
		}
		return false
	}

	// Handle not segments
	if notSegments, ok := groupSegments.(NotGroupSegment); ok {
		if d.AllSegmentsAreMatched(notSegments.Not, context) {
			return false
		}
		return true
	}

	// Handle array of segments (from JSON unmarshaling)
	if segmentArray, ok := groupSegments.([]interface{}); ok {
		for _, groupSegment := range segmentArray {
			if !d.AllSegmentsAreMatched(groupSegment, context) {
				return false
			}
		}
		return true
	}

	// Handle array of segments (typed)
	if segmentArray, ok := groupSegments.([]GroupSegment); ok {
		for _, groupSegment := range segmentArray {
			if !d.AllSegmentsAreMatched(groupSegment, context) {
				return false
			}
		}
		return true
	}

	// Handle segments from JSON unmarshaling (map[string]interface{})
	if segmentMap, ok := groupSegments.(map[string]interface{}); ok {
		// Check if it's an "or" segment
		if orSegments, ok := segmentMap["or"].([]interface{}); ok {
			for _, segment := range orSegments {
				if d.AllSegmentsAreMatched(segment, context) {
					return true
				}
			}
			return false
		}

		// Check if it's an "and" segment
		if andSegments, ok := segmentMap["and"].([]interface{}); ok {
			for _, segment := range andSegments {
				if !d.AllSegmentsAreMatched(segment, context) {
					return false
				}
			}
			return true
		}

		// Check if it's a "not" segment
		if notSegment, ok := segmentMap["not"]; ok {
			return !d.AllSegmentsAreMatched(notSegment, context)
		}
	}

	if d.diagnostics.receivesDebug() {
		d.diagnostics.Debug("no segments matched", logDetails{
			"segments": groupSegments,
		})
	}
	return false
}

// GetMatchedTraffic returns the matched traffic for a given context
func (d *instanceEvaluationDataProvider) GetMatchedTraffic(traffic []Traffic, context Context) *Traffic {
	for _, t := range traffic {
		conditions := (&entityNormalizer{}).selectConditions(t.Conditions, t.Segments, nil, false)
		if conditionsAreMatched(conditions, evaluateDependencies{Context: context, instanceEvaluationDataProvider: d}) {
			if d.diagnostics.receivesDebug() {
				d.diagnostics.Debug("matched traffic rule", logDetails{
					"ruleKey":  t.Key,
					"segments": t.Segments,
				})
			}
			return &t
		}
	}
	return nil
}

// GetMatchedAllocation returns the matched allocation for a given bucket value
func (d *instanceEvaluationDataProvider) GetMatchedAllocation(traffic *Traffic, bucketValue int) *Allocation {
	if traffic.Allocation == nil {
		return nil
	}

	for _, allocation := range traffic.Allocation {
		start := allocation.Range[0]
		end := allocation.Range[1]

		if start <= bucketValue && end >= bucketValue {
			return &allocation
		}
	}

	return nil
}

// GetMatchedForce returns the matched force for a given feature and context
func (d *instanceEvaluationDataProvider) GetMatchedForce(featureKey interface{}, context Context) forceResult {
	result := forceResult{
		Force:      nil,
		ForceIndex: nil,
	}

	var feature *Feature

	switch key := featureKey.(type) {
	case FeatureKey:
		feature = d.GetFeature(key)
	case *Feature:
		feature = key
	default:
		return result
	}

	if feature == nil || feature.Force == nil {
		return result
	}

	for i, currentForce := range feature.Force {
		conditions := (&entityNormalizer{}).selectConditions(currentForce.Conditions, currentForce.Segments, nil, d.schemaVersion == "2")
		if conditionsAreMatched(conditions, evaluateDependencies{Context: context, instanceEvaluationDataProvider: d}) {
			result.Force = &currentForce
			result.ForceIndex = &i
			break
		}
	}
	return result
}

// parseConditionsIfStringified parses conditions if they are stringified
func (d *instanceEvaluationDataProvider) parseConditionsIfStringified(conditions Condition) Condition {
	if conditionStr, ok := conditions.(string); ok {
		if conditionStr == "*" {
			return conditions
		}

		parsedCondition, err := d.parseExpression(conditionStr)
		if err != nil {
			d.diagnostics.Error("Error parsing conditions", logDetails{
				"error":      err,
				"conditions": conditionStr,
			})
			return conditions
		}

		return parsedCondition
	}

	return conditions
}

func (d *instanceEvaluationDataProvider) parseConditionsIfStringifiedUncached(conditions Condition) Condition {
	conditionStr, ok := conditions.(string)
	if !ok || conditionStr == "*" {
		return conditions
	}

	var parsedCondition Condition
	if err := json.Unmarshal([]byte(conditionStr), &parsedCondition); err != nil {
		d.diagnostics.Error("Error parsing conditions", logDetails{
			"error":      err,
			"conditions": conditionStr,
		})
		return conditions
	}
	return parsedCondition
}

// parseSegmentsIfStringified parses segments if they are stringified
func (d *instanceEvaluationDataProvider) parseSegmentsIfStringified(segments interface{}) interface{} {
	if segmentStr, ok := segments.(string); ok {
		if strings.HasPrefix(segmentStr, "{") || strings.HasPrefix(segmentStr, "[") {
			parsedSegments, err := d.parseExpression(segmentStr)
			if err != nil {
				d.diagnostics.Error("Error parsing segments", logDetails{
					"error":    err,
					"segments": segmentStr,
				})
				return segments
			}
			return parsedSegments
		}
	}

	return segments
}

func (d *instanceEvaluationDataProvider) parseVariableOverrideSegments(segments interface{}) (interface{}, error) {
	segmentStr, ok := segments.(string)
	if !ok || (!strings.HasPrefix(segmentStr, "{") && !strings.HasPrefix(segmentStr, "[")) {
		return segments, nil
	}
	return d.parseExpression(segmentStr)
}

func (d *instanceEvaluationDataProvider) parseExpression(raw string) (interface{}, error) {
	d.expressionCacheMu.RLock()
	cached, ok := d.expressionCache[raw]
	cacheOn := d.expressionCacheOn
	d.expressionCacheMu.RUnlock()
	if ok {
		return cached, nil
	}
	if !cacheOn {
		var value interface{}
		err := json.Unmarshal([]byte(raw), &value)
		return value, err
	}

	var value interface{}
	err := json.Unmarshal([]byte(raw), &value)
	if err != nil {
		return nil, err
	}
	d.expressionCacheMu.Lock()
	if !d.expressionCacheOn {
		d.expressionCacheMu.Unlock()
		return value, nil
	}
	if cached, ok = d.expressionCache[raw]; ok {
		d.expressionCacheMu.Unlock()
		return cached, nil
	}
	// Text a package makes up at run time cannot grow the cache without bound.
	// It only saves parsing, so it starts over, as JavaScript's does.
	if len(d.expressionCache) >= expressionCacheLimit {
		d.expressionCache = make(map[string]interface{})
	}
	d.expressionCache[raw] = value
	d.expressionCacheMu.Unlock()
	return value, nil
}

// expressionCacheLimit bounds the conditions text kept parsed per datafile.
const expressionCacheLimit = 1000

func (d *instanceEvaluationDataProvider) closeExpressionCache() {
	d.expressionCacheMu.Lock()
	d.expressionCache = nil
	d.expressionCacheOn = false
	d.expressionCacheMu.Unlock()
}

func (d *instanceEvaluationDataProvider) getCachedExpressionCount() int {
	d.expressionCacheMu.RLock()
	defer d.expressionCacheMu.RUnlock()
	return len(d.expressionCache)
}
