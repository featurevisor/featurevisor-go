package commands

import (
	"encoding/json"
	"fmt"
	"strings"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// SchemaChecked is what a schemas package found for a value: its issues, each a map
// of "path", "code", "mutation" when a mutation set the rule, "message" and
// "params", in the order validation found them, and the constraints a form reads
// at each field a spec expects some for, as a map with the names a spec uses:
// required, minLength, maxLength, min, max, step, multiple, minItems and maxItems,
// or nil for a path that names no field.
type SchemaChecked struct {
	Issues      []map[string]interface{}
	Constraints []map[string]interface{}
	// Excluded are the paths of the fields that do not apply to the value, each a list of keys and
	// row indexes, found by walking the view of the value as expectedExcluded describes.
	Excluded [][]interface{}
}

// SchemaValidator validates a value with a schema of an instance's datafile, for
// schema specs. constraintPaths lists the fields a spec expects constraints for,
// each a path of keys and row indexes, and is empty when it expects none.
type SchemaValidator func(f *featurevisor.Featurevisor, schema string, value interface{}, constraintPaths [][]interface{}, wantExcluded bool) SchemaChecked

var schemaValidator SchemaValidator

// RegisterSchemaValidator gives the CLI a schemas package to run schema specs
// with. The schemas module's CLI registers one, so this SDK does not depend on it.
func RegisterSchemaValidator(validator SchemaValidator) {
	schemaValidator = validator
}

var rerunCommand = "go run cmd/main.go"

// SetRerunCommand sets the command a failure report prints to rerun a case, for
// a CLI built from another module, such as the schemas module's.
func SetRerunCommand(command string) {
	rerunCommand = command
}

// rejectsSchemaSpecs reports whether a Node.js CLI from before schema specs
// rejected the option asking for them. Only the CLI's output, after the first
// line naming the command, is read, since that line names the option too.
func rejectsSchemaSpecs(err error) bool {
	message := err.Error()
	newline := strings.Index(message, "\n")
	if newline == -1 {
		return false
	}
	output := message[newline+1:]
	return strings.Contains(output, "Unknown argument") && strings.Contains(output, "with-schemas")
}

// runSchemaAssertion validates an assertion's value with the registered schemas
// package against the datafile its environment and Target build, under its
// context, as the JavaScript CLI does, so a test proves what applications see.
func runSchemaAssertion(assertion map[string]interface{}, schema string, datafile featurevisor.DatafileContent) AssertionResult {
	result := AssertionResult{}
	fail := func(message string, expected interface{}, actual interface{}) {
		result.HasError = true
		result.Errors += "      ✘ " + message + "\n"
		result.ReportErrors = append(result.ReportErrors, reportError{
			Message:  message,
			Type:     "schema",
			Expected: reportValuePointer(expected),
			Actual:   reportValuePointer(actual),
		})
	}
	expectedConstraints, _ := assertion["expectedConstraints"].([]interface{})
	var found []map[string]interface{}
	var issues []map[string]interface{}
	if _, delivered := datafile.Section("schemas")[schema]; !delivered {
		fail(undeliveredSchemaMessage(schema, assertion, datafile), schema, nil)
	} else if schemaValidator == nil {
		fail("Schema specs need featurevisor-go/schemas. Build the CLI from the schemas module with GOWORK=off go build ./cmd/featurevisor.", "featurevisor-go/schemas", nil)
		return result
	} else {
		level := featurevisor.LogLevelFatal
		f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
			Datafile:        datafile,
			Context:         contextFromAssertion(assertion),
			StickyFeatures:  stickyFeaturesFromAssertion(assertion, "stickyFeatures"),
			StickyVariables: stickyVariablesFromAssertion(assertion),
			LogLevel:        &level,
		})
		paths := [][]interface{}{}
		for _, item := range expectedConstraints {
			path, _ := item.(map[string]interface{})["path"].([]interface{})
			paths = append(paths, path)
		}
		expectedExcluded, wantExcluded := assertion["expectedExcluded"].([]interface{})
		checked := schemaValidator(f, schema, assertion["value"], paths, wantExcluded)
		f.Close()
		issues, found = checked.Issues, checked.Constraints
		issues = checkIssues(assertion, issues, fail)
		if wantExcluded {
			if lines := excludedLines(expectedExcluded, checked.Excluded); len(lines) > 0 {
				actual := make([]interface{}, len(checked.Excluded))
				for index, path := range checked.Excluded {
					actual[index] = path
				}
				fail("The excluded fields differ from expectedExcluded:\n"+strings.Join(lines, "\n"), expectedExcluded, actual)
			}
		}
	}
	if len(expectedConstraints) > 0 {
		if lines := constraintLines(expectedConstraints, found); len(lines) > 0 {
			actual := make([]interface{}, len(found))
			for index, constraints := range found {
				actual[index] = constraints
			}
			fail("The constraints differ from expectedConstraints:\n"+strings.Join(lines, "\n"), expectedConstraints, actual)
		}
	}
	return result
}

// undeliveredSchemaMessage says why an assertion's datafile lacks the schema it tests, for each way it can.
func undeliveredSchemaMessage(schema string, assertion map[string]interface{}, datafile featurevisor.DatafileContent) string {
	target, _ := assertion["target"].(string)
	if target != "" && datafile.SchemaVersion == "2" {
		return fmt.Sprintf("Target %q builds datafiles with schema \"2\", which carry no schemas. Test schema %q without a target, or with one that builds schema \"4\".", target, schema)
	}
	if target != "" {
		return fmt.Sprintf("Target %q does not deliver schema %q. Tag the schema for it, or list it in its includeSchemas.", target, schema)
	}
	// A datafile without a target carries every schema, so this one could not be read.
	where := "The datafile"
	if environment, _ := assertion["environment"].(string); environment != "" {
		where += fmt.Sprintf(" for environment %q", environment)
	}
	return fmt.Sprintf("%s lacks schema %q, since its file could not be read. Run lint to see why.", where, schema)
}

// constraintMembers are the constraints a spec can expect, in the order the contract lists them,
// which a spec's own order is not kept in.
var constraintMembers = []string{"required", "minLength", "maxLength", "min", "max", "step", "multiple", "minItems", "maxItems"}

// constraintLines says how each constraint a spec expects differs from what a form reads, with
// undefined for one the field does not have.
func constraintLines(expected []interface{}, found []map[string]interface{}) []string {
	lines := []string{}
	for index, item := range expected {
		entry, _ := item.(map[string]interface{})
		var actual map[string]interface{}
		if index < len(found) {
			if actual = found[index]; actual == nil {
				lines = append(lines, "       "+compactJSON(entry["path"])+" names no field")
				continue
			}
		}
		members := append([]string{}, constraintMembers...)
		for member := range entry {
			if member != "path" && !containsString(members, member) {
				members = append(members, member)
			}
		}
		for _, member := range members {
			want, given := entry[member]
			if !given {
				continue
			}
			got, has := actual[member]
			if member == "required" && !has {
				got, has = false, true
			}
			if has && jsonEqual(got, want) {
				continue
			}
			text := "undefined"
			if has {
				text = compactJSON(got)
			}
			lines = append(lines, fmt.Sprintf("       %s %s: expected %s, found %s", compactJSON(entry["path"]), member, compactJSON(want), text))
		}
	}
	return lines
}

// excludedLines says how the fields that do not apply differ from those a spec expects, as sets of JSON
// encoded paths, the missing ones first.
func excludedLines(expected []interface{}, found [][]interface{}) []string {
	wanted := map[string]bool{}
	given := map[string]bool{}
	for _, path := range expected {
		wanted[compactJSON(path)] = true
	}
	for _, path := range found {
		given[compactJSON(path)] = true
	}
	lines := []string{}
	for _, path := range expected {
		if text := compactJSON(path); !given[text] {
			lines = append(lines, "       missing: "+text)
			given[text] = true
		}
	}
	for _, path := range found {
		if text := compactJSON(path); !wanted[text] {
			lines = append(lines, "       unexpected: "+text)
			wanted[text] = true
		}
	}
	return lines
}

// checkIssues compares what the schemas package found with what an assertion expects of its
// validity and its issues, and gives the issues found.
func checkIssues(assertion map[string]interface{}, issues []map[string]interface{}, fail func(message string, expected interface{}, actual interface{})) []map[string]interface{} {

	valid := len(issues) == 0
	if expected, ok := assertion["expectedToBeValid"].(bool); ok && expected != valid {
		message := "Expected the value to be invalid, and it is valid."
		if !valid {
			count := "an issue"
			if len(issues) != 1 {
				count = fmt.Sprintf("%d issues", len(issues))
			}
			lines := []string{}
			for _, issue := range issues {
				lines = append(lines, "       "+issueJSON(issue))
			}
			message = fmt.Sprintf("Expected the value to be valid, and it has %s:\n%s", count, strings.Join(lines, "\n"))
		}
		fail(message, expected, valid)
	}

	if expectedIssues, ok := assertion["expectedIssues"].([]interface{}); ok {
		// Each expected issue pairs with one issue found, and every issue found must be expected.
		left := append([]map[string]interface{}{}, issues...)
		missing := []interface{}{}
		for _, raw := range expectedIssues {
			expected, _ := raw.(map[string]interface{})
			index := -1
			for candidate, actual := range left {
				if matchesIssue(expected, actual) {
					index = candidate
					break
				}
			}
			if index == -1 {
				missing = append(missing, raw)
			} else {
				left = append(left[:index], left[index+1:]...)
			}
		}
		if len(missing) > 0 || len(left) > 0 {
			lines := []string{}
			for _, issue := range missing {
				lines = append(lines, "       missing: "+compactJSON(issue))
			}
			for _, issue := range left {
				lines = append(lines, "       unexpected: "+issueJSON(issue))
			}
			actual := make([]interface{}, 0, len(issues))
			for _, issue := range issues {
				actual = append(actual, issue)
			}
			fail("The issues differ from expectedIssues:\n"+strings.Join(lines, "\n"), expectedIssues, actual)
		}
	}
	return issues
}

// matchesIssue reports whether an issue has every field an expected issue gives, params by JSON equality.
func matchesIssue(expected map[string]interface{}, actual map[string]interface{}) bool {
	if path, ok := expected["path"]; ok && !jsonEqual(path, actual["path"]) {
		return false
	}
	for _, field := range []string{"code", "mutation", "message"} {
		if value, ok := expected[field]; ok && !jsonEqual(value, actual[field]) {
			return false
		}
	}
	if params, ok := expected["params"].(map[string]interface{}); ok {
		actualParams, _ := actual["params"].(map[string]interface{})
		for name, value := range params {
			other, found := actualParams[name]
			if !found || !jsonEqual(value, other) {
				return false
			}
		}
	}
	return true
}

// jsonEqual compares two values as JSON, so numbers compare by value whatever their Go type.
func jsonEqual(left interface{}, right interface{}) bool {
	a, errA := json.Marshal(left)
	b, errB := json.Marshal(right)
	if errA != nil || errB != nil {
		return false
	}
	var plainA, plainB interface{}
	if json.Unmarshal(a, &plainA) != nil || json.Unmarshal(b, &plainB) != nil {
		return false
	}
	encodedA, _ := json.Marshal(plainA)
	encodedB, _ := json.Marshal(plainB)
	return string(encodedA) == string(encodedB)
}

// issueJSON writes an issue with its fields in the order the JavaScript CLI writes them.
func issueJSON(issue map[string]interface{}) string {
	parts := []string{}
	for _, key := range []string{"path", "code", "mutation", "message", "params"} {
		value, ok := issue[key]
		if !ok {
			continue
		}
		parts = append(parts, compactJSON(key)+":"+compactJSON(value))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// compactJSON writes a value as JavaScript's JSON.stringify does, without escaping HTML characters.
func compactJSON(value interface{}) string {
	var buffer strings.Builder
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(value) != nil {
		return "null"
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
