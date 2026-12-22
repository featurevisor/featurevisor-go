// Command featurevisor is the Go SDK's CLI with schema specs, which validate
// their values with this schemas package as the JavaScript CLI does. Build it
// from the schemas module:
//
//	GOWORK=off go build -o featurevisor ./cmd/featurevisor
package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"

	"github.com/featurevisor/featurevisor-go/schemas/v4"
	featurevisor "github.com/featurevisor/featurevisor-go/v4"
	"github.com/featurevisor/featurevisor-go/v4/cmd/commands"
)

func main() {
	commands.RegisterSchemaValidator(validate)
	commands.SetRerunCommand("GOWORK=off go run ./cmd/featurevisor")
	commands.Main(os.Args[1:])
}

// validate gives the issues a value has, as a test result shows them, without the
// schema key every issue repeats, and what a form reads at each path a spec expects
// constraints for, once the schema's handle has the value.
func validate(f *featurevisor.Featurevisor, schema string, value interface{}, constraintPaths [][]interface{}, wantExcluded bool) commands.SchemaChecked {
	s := schemas.New(f)
	defer s.Close()
	checked := commands.SchemaChecked{Issues: []map[string]interface{}{}}
	for _, issue := range s.Validate(schema, value).Issues {
		described := map[string]interface{}{
			"path":    issue.Path,
			"code":    string(issue.Code),
			"message": issue.Message,
			"params":  issue.Params,
		}
		if issue.Mutation != "" {
			described["mutation"] = issue.Mutation
		}
		checked.Issues = append(checked.Issues, described)
	}
	if len(constraintPaths) > 0 {
		view := s.Get(schema).WithInput(value)
		for _, path := range constraintPaths {
			// Nil says the path names no field.
			var found map[string]interface{}
			if namesField(view, value, path) {
				found = constraintsAt(view, path)
			}
			checked.Constraints = append(checked.Constraints, found)
		}
	}
	if wantExcluded {
		checked.Excluded = excludedFields(s.Get(schema).WithInput(value), value, []interface{}{}, checked.Excluded)
	}
	return checked
}

// fieldPath writes a path of keys and row indexes as Field takes it, as an issue's own path is written.
func fieldPath(path []any) string { return schemas.Issue{Path: path}.Field() }

// excludedFields walks the view of a value, taking the paths of the fields that do not apply. A list
// the handle renders as a list is walked row by row. Otherwise, for the value itself and every object it
// holds, the keys are the handle's fields in order, then the value's own keys not among them, and an
// excluded field is recorded and not entered, while any other is entered when its value holds more.
func excludedFields(handle *schemas.Handle, value interface{}, path []interface{}, found [][]interface{}) [][]interface{} {
	if list, isList := value.([]interface{}); isList && handle.RenderAs() == schemas.RenderAsList {
		for index, row := range list {
			if isHolder(row) {
				here := append(append([]interface{}{}, path...), index)
				found = excludedFields(handle.Field(fmt.Sprint(index)), row, here, found)
			}
		}
		return found
	}
	held, isObject := value.(map[string]interface{})
	if !isObject && len(path) > 0 {
		return found
	}
	seen := map[string]bool{}
	visit := func(key string, field *schemas.Handle) {
		here := append(append([]interface{}{}, path...), key)
		if field.Excluded() {
			found = append(found, here)
			return
		}
		if inner := held[key]; isHolder(inner) {
			found = excludedFields(field, inner, here, found)
		}
	}
	for _, field := range handle.Fields() {
		seen[field.Name()] = true
		visit(field.Name(), field)
	}
	keys := make([]string, 0, len(held))
	for key := range held {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		visit(key, handle.Field(fieldPath([]any{key})))
	}
	return found
}

// namesField reports whether each step of a path leads somewhere, so a misspelt one does not read as a
// field with no constraints. Text is a key the value holds, a field the object lists, or a key whose
// values the schema describes. A number is a row the value holds, or any row of a list, since a form can
// add it.
func namesField(view *schemas.Handle, value interface{}, path []interface{}) bool {
	at, held := view, value
	for _, step := range path {
		var next interface{}
		if number, isRow := step.(float64); isRow {
			list, _ := held.([]interface{})
			if number < 0 || number != math.Trunc(number) || number >= float64(len(list)) {
				renderAs := at.RenderAs()
				if (renderAs != schemas.RenderAsList && renderAs != schemas.RenderAsMultiselect) || number < 0 || number != math.Trunc(number) {
					return false
				}
			} else {
				next = list[int(number)]
			}
			at = at.Field(strconv.FormatFloat(number, 'f', -1, 64))
		} else {
			key := fmt.Sprint(step)
			object, _ := held.(map[string]interface{})
			inner, holds := object[key]
			child := at.Field(fieldPath([]any{key}))
			if !holds && child.RenderAs() == "" && !listsField(at, key) {
				return false
			}
			at, next = child, inner
		}
		held = next
	}
	return true
}

// listsField reports whether an object's handle lists a field by this key.
func listsField(handle *schemas.Handle, key string) bool {
	for _, field := range handle.Fields() {
		if field.Name() == key {
			return true
		}
	}
	return false
}

// isHolder reports whether a value is an object or a list, which can hold fields of its own.
func isHolder(value interface{}) bool {
	switch value.(type) {
	case map[string]interface{}, []interface{}:
		return true
	}
	return false
}

// constraintsAt gives a field's constraints as a form reads them from a view: the object holding it
// lists them by key, so a row's field reads its row's, and the value itself has its own.
func constraintsAt(view *schemas.Handle, path []interface{}) map[string]interface{} {
	if len(path) == 0 {
		// The value itself, which an object's constraints, listed by field, are not about.
		if view.RenderAs() == schemas.RenderAsObject {
			return map[string]interface{}{}
		}
		return constraintsMap(view.Constraints())
	}
	name, isName := path[len(path)-1].(string)
	if !isName {
		// A row's own place has no constraints of its own.
		return map[string]interface{}{}
	}
	parent := view
	if len(path) > 1 {
		steps := make([]any, len(path)-1)
		for index, step := range path[:len(path)-1] {
			steps[index] = step
			if number, isNumber := step.(float64); isNumber {
				steps[index] = int(number)
			}
		}
		parent = view.Field(fieldPath(steps))
	}
	if constraints, found := parent.FieldConstraints()[name]; found {
		return constraintsMap(constraints)
	}
	return map[string]interface{}{}
}

// constraintsMap names constraints as a spec does, the ones the rules set only.
func constraintsMap(c schemas.FieldConstraints) map[string]interface{} {
	constraints := map[string]interface{}{}
	if c.Required {
		constraints["required"] = true
	}
	if c.MinLength != nil {
		constraints["minLength"] = *c.MinLength
	}
	if c.MaxLength != nil {
		constraints["maxLength"] = *c.MaxLength
	}
	if c.Min != nil {
		constraints["min"] = *c.Min
	}
	if c.Max != nil {
		constraints["max"] = *c.Max
	}
	if c.Step != nil {
		constraints["step"] = *c.Step
	}
	if c.Multiple {
		constraints["multiple"] = true
	}
	if c.MinItems != nil {
		constraints["minItems"] = *c.MinItems
	}
	if c.MaxItems != nil {
		constraints["maxItems"] = *c.MaxItems
	}
	return constraints
}
