package featurevisor

import (
	"encoding/json"
	"errors"
)

// EvaluationReason represents the reason for an evaluation result
type EvaluationReason string

const (
	// Feature specific
	EvaluationReasonFeatureNotFound EvaluationReason = "feature_not_found" // feature is not found in datafile
	EvaluationReasonDisabled        EvaluationReason = "disabled"          // feature is disabled

	// Variations specific
	EvaluationReasonNoVariations      EvaluationReason = "no_variations"      // feature has no variations
	EvaluationReasonVariationDisabled EvaluationReason = "variation_disabled" // feature is disabled, and variation's disabledVariationValue is used

	// Variable specific
	EvaluationReasonVariableNotFound          EvaluationReason = "variable_not_found"          // variable's schema is not defined in the feature
	EvaluationReasonVariableDefault           EvaluationReason = "variable_default"            // default variable value used
	EvaluationReasonVariableDisabled          EvaluationReason = "variable_disabled"           // feature is disabled, and variable's disabledValue is used
	EvaluationReasonVariableOverrideVariation EvaluationReason = "variable_override_variation" // variable overridden from inside a variation
	EvaluationReasonVariableOverrideRule      EvaluationReason = "variable_override_rule"      // variable overridden from inside a rule
	EvaluationReasonConditionsUnmet           EvaluationReason = "conditions_unmet"
	EvaluationReasonVariableComposed          EvaluationReason = "variable_composed"

	// Common
	EvaluationReasonNoMatch   EvaluationReason = "no_match"  // no rules matched
	EvaluationReasonForced    EvaluationReason = "forced"    // against a forced rule
	EvaluationReasonSticky    EvaluationReason = "sticky"    // against a sticky feature
	EvaluationReasonRule      EvaluationReason = "rule"      // against a regular rule
	EvaluationReasonAllocated EvaluationReason = "allocated" // regular allocation based on bucketing

	EvaluationReasonError EvaluationReason = "error" // error
)

// EvaluationType represents the type of evaluation
type EvaluationType string

const (
	EvaluationTypeFlag      EvaluationType = "flag"
	EvaluationTypeVariation EvaluationType = "variation"
	EvaluationTypeVariable  EvaluationType = "variable"
)

// Evaluation represents the result of an evaluation
type Evaluation struct {
	// Required
	Type EvaluationType `json:"type"`
	// Key names the datafile entry the evaluation read: the feature's key for
	// flags, variations and a feature's variables, the feature a module's
	// BeforeEvaluation redirected to when it changed FeatureKey, a global
	// variable's own key, and a package's entry key.
	Key        string           `json:"key,omitempty"`
	FeatureKey FeatureKey       `json:"featureKey,omitempty"`
	Reason     EvaluationReason `json:"reason"`

	// Common
	BucketKey     *BucketKey        `json:"bucketKey,omitempty"`
	BucketValue   *BucketValue      `json:"bucketValue,omitempty"`
	RuleKey       *RuleKey          `json:"ruleKey,omitempty"`
	Error         error             `json:"error,omitempty"`
	Enabled       *bool             `json:"enabled,omitempty"`
	Traffic       *Traffic          `json:"traffic,omitempty"`
	ForceIndex    *int              `json:"forceIndex,omitempty"`
	Force         *Force            `json:"force,omitempty"`
	Conditions    Condition         `json:"conditions,omitempty"`
	StickyFeature *EvaluatedFeature `json:"stickyFeature,omitempty"`

	// Variation
	Variation      *Variation      `json:"variation,omitempty"`
	VariationValue *VariationValue `json:"variationValue,omitempty"`

	// Variable
	VariableKey           *VariableKey    `json:"variableKey,omitempty"`
	VariableValue         VariableValue   `json:"variableValue,omitempty"`
	VariableSchema        *VariableSchema `json:"variableSchema,omitempty"`
	GlobalVariable        *GlobalVariable `json:"globalVariable,omitempty"`
	VariableOverrideIndex *int            `json:"variableOverrideIndex,omitempty"`
	VariableOverrideKey   *string         `json:"variableOverrideKey,omitempty"`
	VariableOverridePath  []string        `json:"variableOverridePath,omitempty"`
	VariableOverridePaths [][]string      `json:"variableOverridePaths,omitempty"`

	// Package
	//
	// Details is a package's own answer, such as a schema validation's, in an
	// evaluation whose Type is the package's, such as "schema".
	Details interface{} `json:"details,omitempty"`

	variableValueSet      bool
	getterValueNormalized bool
}

// evaluationFields is an Evaluation's fields without its JSON methods.
type evaluationFields Evaluation

// MarshalJSON writes an evaluation as JavaScript writes one, its Error as the
// error's message, since an error value has no fields JSON can write.
func (e Evaluation) MarshalJSON() ([]byte, error) {
	written := struct {
		evaluationFields
		Error string `json:"error,omitempty"`
	}{evaluationFields: evaluationFields(e)}
	if e.Error != nil {
		written.Error = e.Error.Error()
	}
	return json.Marshal(written)
}

// UnmarshalJSON reads an evaluation MarshalJSON wrote, its Error an error with
// the message written.
func (e *Evaluation) UnmarshalJSON(data []byte) error {
	var read struct {
		evaluationFields
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(data, &read); err != nil {
		return err
	}
	*e = Evaluation(read.evaluationFields)
	if read.Error != nil {
		e.Error = errors.New(*read.Error)
	}
	return nil
}
