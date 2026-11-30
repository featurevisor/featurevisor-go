package featurevisor

import (
	"encoding/json"
	"fmt"
)

/**
 * Attribute
 */

// AttributeKey represents the key of an attribute
type AttributeKey = string

// AttributeValue represents the value of an attribute
type AttributeValue interface{}

// AttributeObjectValue represents an object with attribute key-value pairs
type AttributeObjectValue map[AttributeKey]AttributeValue

// AttributeType represents the type of an attribute
type AttributeType string

const (
	AttributeTypeBoolean AttributeType = "boolean"
	AttributeTypeString  AttributeType = "string"
	AttributeTypeInteger AttributeType = "integer"
	AttributeTypeDouble  AttributeType = "double"
	AttributeTypeDate    AttributeType = "date"
	AttributeTypeSemver  AttributeType = "semver"
	AttributeTypeObject  AttributeType = "object"
	AttributeTypeArray   AttributeType = "array"
)

// AttributeProperty represents a property of an attribute
type AttributeProperty struct {
	Type        AttributeType `json:"type"`
	Description *string       `json:"description,omitempty"`
}

// Attribute represents an attribute definition
type Attribute struct {
	Archived    *bool                              `json:"archived,omitempty"`
	Key         *AttributeKey                      `json:"key,omitempty"`
	Type        AttributeType                      `json:"type"`
	Description *string                            `json:"description,omitempty"`
	Properties  map[AttributeKey]AttributeProperty `json:"properties,omitempty"`
}

/**
 * Bucket
 */
// BucketBy represents how to bucket users
type BucketBy interface{}

// PlainBucketBy represents a simple bucket by attribute key
type PlainBucketBy = AttributeKey

// AndBucketBy represents an AND condition for bucketing
type AndBucketBy = []AttributeKey

// OrBucketBy represents an OR condition for bucketing
type OrBucketBy struct {
	Or []AttributeKey `json:"or"`
}

/**
 * Condition
 */
// Condition represents a condition for segment matching
type Condition interface{}

// Operator represents the comparison operator
type Operator string

const (
	OperatorEquals                    Operator = "equals"
	OperatorNotEquals                 Operator = "notEquals"
	OperatorExists                    Operator = "exists"
	OperatorNotExists                 Operator = "notExists"
	OperatorIsNull                    Operator = "isNull"
	OperatorNotNull                   Operator = "notNull"
	OperatorEmpty                     Operator = "empty"
	OperatorNotEmpty                  Operator = "notEmpty"
	OperatorGreaterThan               Operator = "greaterThan"
	OperatorGreaterThanOrEquals       Operator = "greaterThanOrEquals"
	OperatorLessThan                  Operator = "lessThan"
	OperatorLessThanOrEquals          Operator = "lessThanOrEquals"
	OperatorContains                  Operator = "contains"
	OperatorNotContains               Operator = "notContains"
	OperatorStartsWith                Operator = "startsWith"
	OperatorEndsWith                  Operator = "endsWith"
	OperatorSemverEquals              Operator = "semverEquals"
	OperatorSemverNotEquals           Operator = "semverNotEquals"
	OperatorSemverGreaterThan         Operator = "semverGreaterThan"
	OperatorSemverGreaterThanOrEquals Operator = "semverGreaterThanOrEquals"
	OperatorSemverLessThan            Operator = "semverLessThan"
	OperatorSemverLessThanOrEquals    Operator = "semverLessThanOrEquals"
	OperatorBefore                    Operator = "before"
	OperatorAfter                     Operator = "after"
	OperatorIncludes                  Operator = "includes"
	OperatorNotIncludes               Operator = "notIncludes"
	OperatorIncludesAny               Operator = "includesAny"
	OperatorNotIncludesAny            Operator = "notIncludesAny"
	OperatorMatches                   Operator = "matches"
	OperatorNotMatches                Operator = "notMatches"
	OperatorIn                        Operator = "in"
	OperatorNotIn                     Operator = "notIn"
)

// ConditionValue represents the value in a condition
type ConditionValue interface{}

// PlainCondition represents a simple condition
type PlainCondition struct {
	Attribute  AttributeKey    `json:"attribute"`
	Operator   Operator        `json:"operator"`
	Value      *ConditionValue `json:"value,omitempty"`
	RegexFlags *string         `json:"regexFlags,omitempty"`
}

// AndCondition represents an AND condition
type AndCondition struct {
	And []Condition `json:"and"`
}

// OrCondition represents an OR condition
type OrCondition struct {
	Or []Condition `json:"or"`
}

// NotCondition represents a NOT condition
type NotCondition struct {
	Not Condition `json:"not"`
}

/**
 * Context
 */
// Context represents the user context with attribute key-value pairs
type Context map[string]interface{}

/**
 * DatafileContent
 */
// DatafileContent represents the content of a datafile
type DatafileContent struct {
	SchemaVersion       string                               `json:"schemaVersion"`
	Revision            string                               `json:"revision"`
	FeaturevisorVersion string                               `json:"featurevisorVersion,omitempty"`
	Segments            map[SegmentKey]Segment               `json:"segments"`
	Features            map[FeatureKey]Feature               `json:"features"`
	Variables           map[GlobalVariableKey]GlobalVariable `json:"variables,omitempty"`
	// Sections holds every other top level key, as JSON decodes it, such as
	// "schemas". One whose value is an object is a section, whose entries
	// packages read by key. Values that are not objects are carried, and
	// replaced whole.
	Sections map[string]interface{} `json:"-"`
}

// datafileOwnKeys are the datafile's own keys. Every other top level key is a
// section or is carried as it is.
var datafileOwnKeys = map[string]bool{
	"schemaVersion": true, "revision": true, "featurevisorVersion": true,
	"segments": true, "features": true, "variables": true,
}

// datafileFields decodes and encodes the datafile's own keys as before sections existed.
type datafileFields DatafileContent

// UnmarshalJSON decodes the datafile's own keys, and keeps every other top level key in Sections.
func (dc *DatafileContent) UnmarshalJSON(data []byte) error {
	var fields datafileFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	fields.Sections = nil
	for key, raw := range keys {
		if datafileOwnKeys[key] {
			continue
		}
		var value interface{}
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if fields.Sections == nil {
			fields.Sections = map[string]interface{}{}
		}
		fields.Sections[key] = value
	}
	*dc = DatafileContent(fields)
	return nil
}

// MarshalJSON encodes the datafile's own keys and its sections.
func (dc DatafileContent) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(datafileFields(dc))
	if err != nil || len(dc.Sections) == 0 {
		return data, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	for key, value := range dc.Sections {
		if datafileOwnKeys[key] {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		object[key] = encoded
	}
	return json.Marshal(object)
}

// Section returns a section by name, such as "schemas", or nil when the datafile has none.
func (dc DatafileContent) Section(name string) map[string]interface{} {
	section, _ := dc.Sections[name].(map[string]interface{})
	return section
}

// FromJSON parses a JSON string and returns a DatafileContent
func (dc *DatafileContent) FromJSON(jsonStr string) error {
	return json.Unmarshal([]byte(jsonStr), dc)
}

// ToJSON converts a DatafileContent to JSON string
func (dc *DatafileContent) ToJSON() (string, error) {
	bytes, err := json.Marshal(dc)
	if err != nil {
		return "", fmt.Errorf("failed to marshal DatafileContent to JSON: %w", err)
	}
	return string(bytes), nil
}

/**
 * Feature
 */
// FeatureKey represents the key of a feature
type FeatureKey = string

// Feature represents a feature in the datafile
type Feature struct {
	Conditions             Condition                      `json:"conditions,omitempty"`
	Key                    *FeatureKey                    `json:"key,omitempty"`
	Hash                   *string                        `json:"hash,omitempty"`
	Deprecated             *bool                          `json:"deprecated,omitempty"`
	RequiredFeatures       []RequiredFeature              `json:"requiredFeatures,omitempty"`
	RequiredVariables      []RequiredVariable             `json:"-"`
	VariablesSchema        map[VariableKey]VariableSchema `json:"variablesSchema,omitempty"`
	DisabledVariationValue *VariationValue                `json:"disabledVariationValue,omitempty"`
	Variations             []Variation                    `json:"variations,omitempty"`
	BucketBy               BucketBy                       `json:"bucketBy"`
	Traffic                []Traffic                      `json:"traffic"`
	Force                  []Force                        `json:"force,omitempty"`
}

func (feature *Feature) UnmarshalJSON(data []byte) error {
	type alias Feature
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*feature = Feature(decoded)
	if raw, exists := fields["conditions"]; exists && string(raw) == "null" {
		feature.Conditions = nullSelector{}
	}
	return nil
}

// ParsedFeature represents a parsed feature
type ParsedFeature struct {
	Conditions             Condition                      `json:"conditions,omitempty"`
	Key                    FeatureKey                     `json:"key"`
	Archived               *bool                          `json:"archived,omitempty"`
	Deprecated             *bool                          `json:"deprecated,omitempty"`
	Description            string                         `json:"description"`
	Tags                   []Tag                          `json:"tags"`
	RequiredFeatures       []RequiredFeature              `json:"requiredFeatures,omitempty"`
	RequiredVariables      []RequiredVariable             `json:"-"`
	BucketBy               BucketBy                       `json:"bucketBy"`
	DisabledVariationValue *VariationValue                `json:"disabledVariationValue,omitempty"`
	VariablesSchema        map[VariableKey]VariableSchema `json:"variablesSchema,omitempty"`
	Variations             []Variation                    `json:"variations,omitempty"`
	Expose                 interface{}                    `json:"expose,omitempty"` // ExposeByEnvironment | Expose
	Force                  interface{}                    `json:"force,omitempty"`  // ForceByEnvironment | Force[]
	Rules                  interface{}                    `json:"rules,omitempty"`  // RulesByEnvironment | Rule[]
}

// EvaluatedFeature represents an evaluated feature
type EvaluatedFeature struct {
	Enabled   bool                          `json:"enabled"`
	Variation *VariationValue               `json:"variation,omitempty"`
	Variables map[VariableKey]VariableValue `json:"variables,omitempty"`
}

// EvaluatedFeatures represents evaluated features
type EvaluatedFeatures map[FeatureKey]EvaluatedFeature

// StickyFeatures represents sticky features
type StickyFeatures = EvaluatedFeatures

// StickyVariables stores sticky values for global variables.
type StickyVariables map[GlobalVariableKey]VariableValue

// EvaluatedVariables stores evaluated global variable values.
type EvaluatedVariables map[GlobalVariableKey]VariableValue

// RequiredFeatureOptions describes the canonical requiredFeatures object form.
type RequiredFeatureOptions struct {
	Feature   FeatureKey      `json:"feature"`
	Enabled   *bool           `json:"enabled,omitempty"`
	Variation *VariationValue `json:"variation,omitempty"`
}

// RequiredFeature is a feature prerequisite leaf or recursive and, or, or not group.
type RequiredFeature interface{}

// RequiredVariableOptions describes one evaluated variable prerequisite.
type RequiredVariableOptions struct {
	Feature    *FeatureKey    `json:"feature,omitempty"`
	Variable   string         `json:"variable"`
	Path       interface{}    `json:"path,omitempty"`
	Operator   Operator       `json:"operator"`
	Value      ConditionValue `json:"value,omitempty"`
	RegexFlags *string        `json:"regexFlags,omitempty"`
	valueSet   bool
}

// UnmarshalJSON preserves whether a required variable operand was supplied.
func (required *RequiredVariableOptions) UnmarshalJSON(data []byte) error {
	type alias RequiredVariableOptions
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*required = RequiredVariableOptions(decoded)
	_, required.valueSet = fields["value"]
	return nil
}

// RequiredVariable is an evaluated variable prerequisite leaf or recursive group.
type RequiredVariable interface{}

// Weight represents a weight value (0 to 100)
type Weight = float64

// EnvironmentKey represents the key of an environment
type EnvironmentKey = string

// Tag represents a tag
type Tag = string

// RuleKey represents the key of a rule
type RuleKey = string

// Rule represents a rule
type Rule struct {
	Conditions        Condition                          `json:"conditions,omitempty"`
	Key               RuleKey                            `json:"key"`
	Description       *string                            `json:"description,omitempty"`
	Segments          interface{}                        `json:"segments"` // GroupSegment | GroupSegment[]
	Percentage        Weight                             `json:"percentage"`
	Enabled           *bool                              `json:"enabled,omitempty"`
	Variation         *VariationValue                    `json:"variation,omitempty"`
	Variables         map[string]VariableValue           `json:"variables,omitempty"`
	VariationWeights  map[string]Weight                  `json:"variationWeights,omitempty"`
	VariableOverrides map[VariableKey][]VariableOverride `json:"variableOverrides,omitempty"`
}

// RulesByEnvironment represents rules by environment
type RulesByEnvironment map[EnvironmentKey][]Rule

// Force represents a force rule
type Force struct {
	Conditions interface{}              `json:"conditions,omitempty"` // Condition | Condition[]
	Segments   interface{}              `json:"segments,omitempty"`   // GroupSegment | GroupSegment[]
	Enabled    *bool                    `json:"enabled,omitempty"`
	Variation  *VariationValue          `json:"variation,omitempty"`
	Variables  map[string]VariableValue `json:"variables,omitempty"`
}

// ForceByEnvironment represents force rules by environment
type ForceByEnvironment map[EnvironmentKey][]Force

// Expose represents exposure settings
type Expose interface{}

// ExposeByEnvironment represents exposure settings by environment
type ExposeByEnvironment map[EnvironmentKey]Expose

/**
 * Segment
 */
// SegmentKey represents the key of a segment
type SegmentKey = string

// Segment represents a segment definition
type Segment struct {
	Archived    *bool       `json:"archived,omitempty"`
	Key         *SegmentKey `json:"key,omitempty"`
	Conditions  interface{} `json:"conditions"` // Condition | Condition[] | string
	Description *string     `json:"description,omitempty"`
}

// PlainGroupSegment represents a simple group segment
type PlainGroupSegment = SegmentKey

// AndGroupSegment represents an AND group segment
type AndGroupSegment struct {
	And []GroupSegment `json:"and"`
}

// OrGroupSegment represents an OR group segment
type OrGroupSegment struct {
	Or []GroupSegment `json:"or"`
}

// NotGroupSegment represents a NOT group segment
type NotGroupSegment struct {
	Not GroupSegment `json:"not"`
}

// GroupSegment represents a group of segments
type GroupSegment interface{}

/**
 * Traffic
 */
// Percentage represents a percentage value (0 to 100,000)
type Percentage = int

// Range represents a range [start, end]
type Range = [2]Percentage

// Allocation represents an allocation
type Allocation struct {
	Variation VariationValue `json:"variation"`
	Range     Range          `json:"range"`
}

// Traffic represents traffic configuration
type Traffic struct {
	Conditions        Condition                          `json:"conditions,omitempty"`
	Key               RuleKey                            `json:"key"`
	Segments          interface{}                        `json:"segments,omitempty"` // GroupSegment | GroupSegment[] | "*"
	Percentage        Percentage                         `json:"percentage"`
	Enabled           *bool                              `json:"enabled,omitempty"`
	Variation         *VariationValue                    `json:"variation,omitempty"`
	Variables         map[string]VariableValue           `json:"variables,omitempty"`
	VariationWeights  map[string]Weight                  `json:"variationWeights,omitempty"`
	VariableOverrides map[VariableKey][]VariableOverride `json:"variableOverrides,omitempty"`
	Allocation        []Allocation                       `json:"allocation,omitempty"`
}

/**
 * Variable
 */
// VariableKey represents the key of a variable
type VariableKey = string

// GlobalVariableKey represents an independently evaluated variable key.
type GlobalVariableKey = string

// VariableType represents the type of a variable
type VariableType string

const (
	VariableTypeBoolean VariableType = "boolean"
	VariableTypeString  VariableType = "string"
	VariableTypeInteger VariableType = "integer"
	VariableTypeNumber  VariableType = "number"
	// VariableTypeDouble is the earlier spelling of VariableTypeNumber. Both read the same.
	VariableTypeDouble VariableType = "double"
	VariableTypeArray  VariableType = "array"
	VariableTypeObject VariableType = "object"
	VariableTypeJSON   VariableType = "json"
)

// VariableValue represents the value of a variable
type VariableValue interface{}

// Value represents schema validation values
type Value interface{}

// SchemaKey represents reusable schema key
type SchemaKey = string

// Schema represents JSON schema-like validations used by variable schema.
type Schema struct {
	Type                 *VariableType `json:"type,omitempty"`
	Properties           SchemaMap     `json:"properties,omitempty"`
	AdditionalProperties interface{}   `json:"additionalProperties,omitempty"` // bool | Schema
	Required             []string      `json:"required,omitempty"`
	Items                *Schema       `json:"items,omitempty"`
	OneOf                []Schema      `json:"oneOf,omitempty"`
	Enum                 []Value       `json:"enum,omitempty"`
	Const                VariableValue `json:"const,omitempty"`
	Minimum              *float64      `json:"minimum,omitempty"`
	Maximum              *float64      `json:"maximum,omitempty"`
	MinLength            *int          `json:"minLength,omitempty"`
	MaxLength            *int          `json:"maxLength,omitempty"`
	Pattern              *string       `json:"pattern,omitempty"`
	MinItems             *int          `json:"minItems,omitempty"`
	MaxItems             *int          `json:"maxItems,omitempty"`
	UniqueItems          *bool         `json:"uniqueItems,omitempty"`
}

// SchemaMap represents schema object properties map.
type SchemaMap map[string]Schema

// VariableObjectValue represents an object with variable key-value pairs
type VariableObjectValue map[string]VariableValue

// VariableOverrideSegments represents variable override with segments
type VariableOverrideSegments struct {
	Segments interface{} `json:"segments"` // GroupSegment | GroupSegment[]
}

// VariableOverrideConditions represents variable override with conditions
type VariableOverrideConditions struct {
	Conditions interface{} `json:"conditions"` // Condition | Condition[]
}

// VariableOverride represents a variable override
type VariableOverride struct {
	Key               *string            `json:"key,omitempty"`
	KeyPath           []string           `json:"keyPath,omitempty"`
	Value             VariableValue      `json:"value"`
	Conditions        interface{}        `json:"conditions,omitempty"` // Condition | Condition[]
	Segments          interface{}        `json:"segments,omitempty"`   // GroupSegment | GroupSegment[]
	RequiredFeatures  []RequiredFeature  `json:"requiredFeatures,omitempty"`
	RequiredVariables []RequiredVariable `json:"-"`
}

// VariableMutationPathPart is a compiled object key, array index, or first item selector.
type VariableMutationPathPart interface{}

// VariableMutationOperation is one immutable compiled override operation.
type VariableMutationOperation struct {
	Op       string        `json:"op"`
	Path     interface{}   `json:"path"`
	Value    VariableValue `json:"value,omitempty"`
	ValueSet bool          `json:"-"`
	decoded  bool
}

// UnmarshalJSON preserves explicit null mutation operands.
func (operation *VariableMutationOperation) UnmarshalJSON(data []byte) error {
	type alias VariableMutationOperation
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*operation = VariableMutationOperation(decoded)
	_, operation.ValueSet = fields["value"]
	operation.decoded = true
	return nil
}

// VariableOverrideStep is one forward only step in an accumulating override program.
type VariableOverrideStep struct {
	Key               string                      `json:"key"`
	KeyPath           []string                    `json:"keyPath,omitempty"`
	Conditions        interface{}                 `json:"conditions,omitempty"`
	Segments          interface{}                 `json:"segments,omitempty"`
	RequiredFeatures  []RequiredFeature           `json:"requiredFeatures,omitempty"`
	RequiredVariables []RequiredVariable          `json:"-"`
	Operations        []VariableMutationOperation `json:"operations"`
	OnMatch           interface{}                 `json:"onMatch"`
	OnMiss            interface{}                 `json:"onMiss"`
}

// GlobalVariable represents an independently evaluated variable in a datafile.
type GlobalVariable struct {
	Conditions             Condition              `json:"conditions,omitempty"`
	Compose                interface{}            `json:"compose,omitempty"`
	Hash                   *string                `json:"hash,omitempty"`
	Deprecated             *bool                  `json:"deprecated,omitempty"`
	Type                   VariableType           `json:"type,omitempty"`
	DefaultValue           VariableValue          `json:"defaultValue"`
	DisabledValue          VariableValue          `json:"disabledValue,omitempty"`
	UseDefaultWhenDisabled bool                   `json:"useDefaultWhenDisabled,omitempty"`
	RequiredFeatures       []RequiredFeature      `json:"requiredFeatures,omitempty"`
	RequiredVariables      []RequiredVariable     `json:"-"`
	Overrides              []VariableOverride     `json:"overrides,omitempty"`
	OverrideProgram        []VariableOverrideStep `json:"overrideProgram,omitempty"`
	defaultValueSet        bool
	disabledValueSet       bool
}

func (variable *GlobalVariable) UnmarshalJSON(data []byte) error {
	type alias GlobalVariable
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*variable = GlobalVariable(decoded)
	if raw, exists := fields["conditions"]; exists && string(raw) == "null" {
		variable.Conditions = nullSelector{}
	}
	_, variable.defaultValueSet = fields["defaultValue"]
	_, variable.disabledValueSet = fields["disabledValue"]
	return nil
}

// VariableSchema represents the schema of a variable
type VariableSchema struct {
	Deprecated             *bool          `json:"deprecated,omitempty"`
	Key                    *VariableKey   `json:"key,omitempty"`
	Type                   VariableType   `json:"type,omitempty"`
	Schema                 *SchemaKey     `json:"schema,omitempty"`
	Properties             SchemaMap      `json:"properties,omitempty"`
	AdditionalProperties   interface{}    `json:"additionalProperties,omitempty"` // bool | Schema
	Required               []string       `json:"required,omitempty"`
	Items                  *Schema        `json:"items,omitempty"`
	OneOf                  []Schema       `json:"oneOf,omitempty"`
	Enum                   []Value        `json:"enum,omitempty"`
	Const                  VariableValue  `json:"const,omitempty"`
	Minimum                *float64       `json:"minimum,omitempty"`
	Maximum                *float64       `json:"maximum,omitempty"`
	MinLength              *int           `json:"minLength,omitempty"`
	MaxLength              *int           `json:"maxLength,omitempty"`
	Pattern                *string        `json:"pattern,omitempty"`
	MinItems               *int           `json:"minItems,omitempty"`
	MaxItems               *int           `json:"maxItems,omitempty"`
	UniqueItems            *bool          `json:"uniqueItems,omitempty"`
	DefaultValue           VariableValue  `json:"defaultValue"`
	Description            *string        `json:"description,omitempty"`
	UseDefaultWhenDisabled *bool          `json:"useDefaultWhenDisabled,omitempty"`
	DisabledValue          *VariableValue `json:"disabledValue,omitempty"`
	defaultValueSet        bool
	disabledValueSet       bool
}

func (schema *VariableSchema) UnmarshalJSON(data []byte) error {
	type alias VariableSchema
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*schema = VariableSchema(decoded)
	_, schema.defaultValueSet = fields["defaultValue"]
	_, schema.disabledValueSet = fields["disabledValue"]
	return nil
}

/**
 * Variation
 */
// VariationValue represents the value of a variation
type VariationValue = string

// Variation represents a variation
type Variation struct {
	Description       *string                            `json:"description,omitempty"`
	Value             VariationValue                     `json:"value"`
	Weight            *Weight                            `json:"weight,omitempty"`
	Variables         map[VariableKey]VariableValue      `json:"variables,omitempty"`
	VariableOverrides map[VariableKey][]VariableOverride `json:"variableOverrides,omitempty"`
}
