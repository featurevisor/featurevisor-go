package commands

import (
	"encoding/json"
	"fmt"
	"strings"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// SchemaValidator validates a value with a schema of an instance's datafile, for
// schema specs. It returns the issues found, each a map of "path", "code",
// "mutation" when a mutation set the rule, "message" and "params", in the order
// validation found them.
type SchemaValidator func(f *featurevisor.Featurevisor, schema string, value interface{}) []map[string]interface{}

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
	if _, found := datafile.Section("schemas")[schema]; !found {
		target, _ := assertion["target"].(string)
		if target == "" {
			target = "undefined"
		}
		fail(fmt.Sprintf("Target %q does not deliver schema %q. Tag the schema for it, or list it in its includeSchemas.", target, schema), schema, nil)
		return result
	}
	if schemaValidator == nil {
		fail("Schema specs need featurevisor-go/schemas. Build the CLI from the schemas module with GOWORK=off go build ./cmd/featurevisor.", "featurevisor-go/schemas", nil)
		return result
	}
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
		Datafile: datafile,
		Context:  contextFromAssertion(assertion),
		LogLevel: &level,
	})
	issues := schemaValidator(f, schema, assertion["value"])
	f.Close()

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
	return result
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
