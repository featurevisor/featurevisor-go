package schemas

import (
	"context"
	"encoding/json"
	"fmt"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

func fmtType(value any) string { return fmt.Sprintf("%T", value) }

// Code says what went wrong with a value, such as CodeRequired or CodeMinLength.
type Code string

const (
	CodeType                 Code = "type"
	CodeConst                Code = "const"
	CodeEnum                 Code = "enum"
	CodeMinimum              Code = "minimum"
	CodeMaximum              Code = "maximum"
	CodeExclusiveMinimum     Code = "exclusiveMinimum"
	CodeExclusiveMaximum     Code = "exclusiveMaximum"
	CodeMultipleOf           Code = "multipleOf"
	CodeMinLength            Code = "minLength"
	CodeMaxLength            Code = "maxLength"
	CodePattern              Code = "pattern"
	CodeFormat               Code = "format"
	CodeMinItems             Code = "minItems"
	CodeMaxItems             Code = "maxItems"
	CodeUniqueItems          Code = "uniqueItems"
	CodeRequired             Code = "required"
	CodeAdditionalProperties Code = "additionalProperties"
	CodeOneOf                Code = "oneOf"
	CodeRefine               Code = "refine"
	CodeRefineError          Code = "refineError"
	CodeSchemaNotFound       Code = "schemaNotFound"
)

// EvaluationType is the Type of a schema validation's evaluation, as modules see
// it in AfterEvaluation and ObserveEvaluation, with the schema's key as its Key.
const EvaluationType featurevisor.EvaluationType = "schema"

// Why a schema's evaluation answered as it did: its rules passed, failed, or the
// datafile has no such schema. An evaluation that failed, such as one whose
// mutation's conditions read a dependency cycle, answers "error".
const (
	ReasonValid          featurevisor.EvaluationReason = "valid"
	ReasonInvalid        featurevisor.EvaluationReason = "invalid"
	ReasonSchemaNotFound featurevisor.EvaluationReason = "schema_not_found"
)

// EvaluationDetails is what a schema's evaluation tells modules about a
// validation of its rules, in the evaluation's Details: never a value and never
// a message, since either can carry what people typed. Checks in code run after
// the evaluation, so they are not in it. Every valid validation of a schema
// shares one, so read it and never change it.
type EvaluationDetails struct {
	Valid bool `json:"valid"`
	// Hash names the rules that answered, so versions of a schema can be compared. Empty for a missing schema.
	Hash string `json:"hash,omitempty"`
	// Issues are each issue by its path, its code and the mutation that set its rule.
	Issues []EvaluationIssue `json:"issues"`
}

// EvaluationIssue is an issue as a schema's evaluation tells modules about it.
type EvaluationIssue struct {
	// Path is the issue's own path, keys as strings and list indexes as ints.
	Path []any `json:"path"`
	Code Code  `json:"code"`
	// Refine is the key of the issues entry that reported it, or empty for any other issue.
	Refine string `json:"refine,omitempty"`
	// Mutation is the key of the mutation that set or changed the rule, or empty when none did.
	Mutation string `json:"mutation,omitempty"`
}

// noIssues is the issues of every valid answer, which has none to list.
var noIssues = []EvaluationIssue{}

// Issue is one problem with a value, with what an application needs to word it.
type Issue struct {
	// Message comes from the form's, the schema's or the application's messages, or the default.
	Message string `json:"message"`
	// Path is where the issue is in the value: keys as strings and list indexes as ints. Empty for the value itself.
	Path []any `json:"path"`
	Code Code  `json:"code"`
	// Params are what a message can name, such as minLength and length, and the field's title.
	Params map[string]any `json:"params"`
	// Schema is the key of the schema validated, such as "signUp".
	Schema string `json:"schema"`
	// Mutation is the key of the mutation that set or changed the rule, or empty when none did.
	Mutation string `json:"mutation,omitempty"`
}

// MarshalJSON writes an issue as JavaScript's SchemaIssue is, with an empty path and params as [] and {}.
func (issue Issue) MarshalJSON() ([]byte, error) {
	type plainIssue Issue
	if issue.Path == nil {
		issue.Path = []any{}
	}
	if issue.Params == nil {
		issue.Params = map[string]any{}
	}
	return json.Marshal(plainIssue(issue))
}

// Field gives the path as a field name with dots, such as "items.0.name".
func (issue Issue) Field() string { return formatPath(issue.Path) }

func (issue Issue) String() string {
	if len(issue.Path) == 0 {
		return fmt.Sprintf("%s (%s)", issue.Message, issue.Code)
	}
	return fmt.Sprintf("%s: %s (%s)", issue.Field(), issue.Message, issue.Code)
}

// Result is what validating a value found.
type Result struct {
	// Value is the value as the rules read it when it passed: the value given where they read all of it
	// as it is, and otherwise the maps and slices they work with. With issues, it is the value given.
	Value any
	// Issues are empty when the value passes.
	Issues []Issue
}

// MarshalJSON writes a result as Standard Schema does: {"value": ...} when it passed and
// {"issues": [...]} when it failed, and nothing else.
func (result Result) MarshalJSON() ([]byte, error) {
	if len(result.Issues) == 0 {
		return json.Marshal(struct {
			Value any `json:"value"`
		}{result.Value})
	}
	return json.Marshal(struct {
		Issues []Issue `json:"issues"`
	}{result.Issues})
}

// Valid reports whether the value passed.
func (result Result) Valid() bool { return len(result.Issues) == 0 }

// Error is what Parse returns when a value fails, with the issues found.
type Error struct {
	// Schema is the key of the schema validated, such as "signUp".
	Schema string
	Issues []Issue
}

func (err *Error) Error() string {
	count := fmt.Sprintf("%d issues", len(err.Issues))
	if len(err.Issues) == 1 {
		count = "1 issue"
	}
	first := ""
	if len(err.Issues) > 0 {
		first = " " + err.Issues[0].Message
	}
	return err.Schema + ": " + count + "." + first
}

// Flatten groups the issues by field, for an error response.
func (err *Error) Flattened() FlattenedIssues { return flatten(err.Issues) }

// MessageInfo is what a message function and a translator get besides the issue.
type MessageInfo struct {
	context featurevisor.Context
}

// Context is the instance's context, with any given to the validation merged over it.
func (info *MessageInfo) Context() featurevisor.Context { return info.context }

// Message words an issue: a Template, or a MessageFunc.
type Message interface{ isMessage() }

// Template is a message such as "Use at least {minLength} characters", filled from the issue's params.
type Template string

// MessageFunc words a message in code from an issue's params.
type MessageFunc func(params map[string]any, info *MessageInfo) string

func (Template) isMessage()    {}
func (MessageFunc) isMessage() {}

// Options are for every schema of a Schemas instance.
type Options struct {
	// Messages word issues by code, where neither a form nor a schema words them.
	Messages map[Code]Message
	// Translate is the last step for every issue, such as translating its message. An empty string keeps it.
	Translate func(issue Issue, info *MessageInfo) string
}

// CheckInfo is what a check in code gets besides the value at its path.
type CheckInfo struct {
	// Input is the whole value being validated. For a search or a lookup outside
	// validation, the values WithInput gave, or nil without them.
	Input any
	// Context is the instance's context, with any given to the call merged over it.
	Context featurevisor.Context
}

// Read gives the value at a path in the input, such as "password" or "items.0.name", or nil.
func (info CheckInfo) Read(path string) any {
	current := info.Input
	for _, step := range parsePath(path) {
		switch step.kind {
		case stepKey:
			object := asMap(current)
			if object == nil {
				return nil
			}
			current = object[step.key]
		case stepIndex:
			list, ok := asList(current)
			if !ok || step.index >= len(list) {
				return nil
			}
			current = list[step.index]
		default:
			return nil
		}
	}
	return current
}

// Refinement is a check in code that rules cannot express, such as whether a
// username is taken. It gets the value at its path and passes with true. It
// runs after the rules, and only where they found no issue at or inside its
// path, nor in a field it reads. A check that returns an error reports
// refineError. Checks run concurrently, each in its own goroutine.
type Refinement struct {
	Key string
	// Path is the value it checks, such as "confirm", "items[].name" or "labels.*". Empty for the whole value.
	Path string
	// Reads are the fields besides its own it reads, so their issues hold it back.
	Reads []string
	// Message is its message, a template that schema messages for its key can replace.
	Message string
	Check   func(ctx context.Context, value any, info CheckInfo) (bool, error)
	// Verify is Check that also gives the params of a failure, which join the issue's and fill its
	// message, never over refine or title. It is used instead of Check when it is set.
	Verify func(ctx context.Context, value any, info CheckInfo) (bool, map[string]any, error)
}

// OptionSource gives a field choices from the application, such as cities from
// a service. Search suggests them as a person types, and Lookup checks a value
// when validating, which fails with enum when it finds nothing.
type OptionSource struct {
	Key string
	// Path is the field it serves, such as "city", or "tags[]" for a list's items.
	Path string
	// Reads are the fields besides its own it reads, such as a country for cities.
	Reads []string
	// Message is the message when a lookup finds nothing.
	Message string
	// Search returns values, or maps with a "value" and what to show, such as a "title".
	Search func(ctx context.Context, query string, info CheckInfo) ([]any, error)
	// Lookup returns the choice for a value: nil or false for none, and a map for
	// what it says about the choice, such as its "title".
	Lookup func(ctx context.Context, value any, info CheckInfo) (any, error)
}

// HandleOptions are what a form brings to a schema's handle.
type HandleOptions struct {
	// Messages word issues as a schema's messages do: a key holding a message, a Template, a MessageFunc or
	// a string, is an issue code, and a key holding a map is a field path, read as Field reads one. So
	// {"address.city": {"minLength": "..."}} and {"address": {"city": {"minLength": "..."}}} word the same
	// field. The value itself is the top level, "items[]" every item and "labels.*" every value of an open
	// object. A map[Code]Message or a map[string]map[Code]Message is read too.
	Messages map[string]any
	// Refine are checks in code, named as JavaScript's refine option.
	Refine        []Refinement
	OptionSources []OptionSource
}

// ValidateOptions are for one validation.
type ValidateOptions struct {
	// Context is merged over the instance's, for rules that change by segment.
	Context featurevisor.Context
}

// FieldConstraints are the HTML validation attributes a field's rules imply, such as
// required and maxlength. A nil pointer means the rules do not set one.
type FieldConstraints struct {
	// Required is whether an input left empty fails the rules.
	Required  bool     `json:"required,omitempty"`
	MinLength *int     `json:"minLength,omitempty"`
	MaxLength *int     `json:"maxLength,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	// Step is 1 for an integer, and a multipleOf as it is.
	Step *float64 `json:"step,omitempty"`
	// Multiple is whether the field is a list, as a multiple select is.
	Multiple bool `json:"multiple,omitempty"`
	// MinItems and MaxItems are a list's limits, so an add button can stop at the limit and a counter say "3 of 20".
	MinItems *int `json:"minItems,omitempty"`
	MaxItems *int `json:"maxItems,omitempty"`
}

// Attributes gives the constraints as HTML attributes, only those set.
func (c FieldConstraints) Attributes() map[string]any {
	attributes := map[string]any{}
	if c.Required {
		attributes["required"] = true
	}
	if c.MinLength != nil {
		attributes["minlength"] = *c.MinLength
	}
	if c.MaxLength != nil {
		attributes["maxlength"] = *c.MaxLength
	}
	if c.Min != nil {
		attributes["min"] = *c.Min
	}
	if c.Max != nil {
		attributes["max"] = *c.Max
	}
	if c.Step != nil {
		attributes["step"] = *c.Step
	}
	if c.Multiple {
		attributes["multiple"] = true
	}
	return attributes
}

// Option is a choice a field allows, as its value with what the schema says about it.
type Option struct {
	Value any
	// Fields are what the schema or the source says about the choice, "value" included.
	Fields map[string]any
}

// MarshalJSON writes an option as JavaScript's SchemaOption is: its fields as members, "value" among them.
func (option Option) MarshalJSON() ([]byte, error) {
	if len(option.Fields) == 0 {
		return json.Marshal(map[string]any{"value": option.Value})
	}
	return json.Marshal(option.Fields)
}

func newOption(value any, entry map[string]any) Option {
	fields := make(map[string]any, len(entry)+1)
	for key, field := range entry {
		fields[key] = field
	}
	fields["value"] = value
	return Option{Value: value, Fields: fields}
}

// Title is the choice's title, or empty without one.
func (option Option) Title() string {
	title, _ := option.Fields["title"].(string)
	return title
}

// RenderAs is what a field's rules say it renders as, for choosing an input.
type RenderAs string

const (
	RenderAsText        RenderAs = "text"
	RenderAsDate        RenderAs = "date"
	RenderAsDateTime    RenderAs = "date-time"
	RenderAsVersion     RenderAs = "version"
	RenderAsNumber      RenderAs = "number"
	RenderAsBoolean     RenderAs = "boolean"
	RenderAsSelect      RenderAs = "select"
	RenderAsMultiselect RenderAs = "multiselect"
	RenderAsObject      RenderAs = "object"
	RenderAsList        RenderAs = "list"
)

// DecodeError is what ParseAs returns when a value passes its rules and cannot be decoded into the type asked for.
type DecodeError struct {
	// Schema is the key of the schema validated, such as "signUp".
	Schema string
	Err    error
}

func (err *DecodeError) Error() string { return err.Schema + ": " + err.Err.Error() }

func (err *DecodeError) Unwrap() error { return err.Err }
