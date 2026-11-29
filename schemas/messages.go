package schemas

import (
	"regexp"
	"strings"
)

// scope holds a schema's messages, for issues below base, the depth of the node carrying them.
type scope struct {
	messages map[string]any
	base     int
}

// lookup is where an issue's message is looked for: the field's message path,
// with [] for items and * for an open object's values, the schema messages
// around it, the field's title and an issue entry's own message.
type lookup struct {
	mpath  []string
	scopes []scope
	title  string
	own    string
}

// sources are what wording an instance and a form bring, for one validation.
type sources struct {
	// form holds a form's messages by message path, joined.
	form map[string]map[Code]Message
	app  map[Code]Message
	info *MessageInfo
}

const messageSeparator = "\x1f"

func formMessages(messages map[string]map[Code]Message) map[string]map[Code]Message {
	byPath := map[string]map[Code]Message{}
	for field, codes := range messages {
		key := strings.Join(messagePath(field), messageSeparator)
		if byPath[key] == nil {
			byPath[key] = map[Code]Message{}
		}
		for code, message := range codes {
			byPath[key][code] = message
		}
	}
	return byPath
}

func navigate(messages map[string]any, steps []string, from int) map[string]any {
	var current any = messages
	for _, s := range steps[from:] {
		object := asMap(current)
		if object == nil {
			return nil
		}
		current = object[s]
	}
	return asMap(current)
}

func formatParam(value any) string {
	switch v := value.(type) {
	case []any:
		parts := make([]string, len(v))
		for index, item := range v {
			parts[index] = formatParam(item)
		}
		return strings.Join(parts, ", ")
	case string:
		return v
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	}
	if n, ok := number(value); ok {
		return numberText(n)
	}
	return stringify(value)
}

var placeholder = regexp.MustCompile(`\{\{|\}\}|\{([^{}]*)\}`)

// fillTemplate fills {name} from params. Lists are joined with commas, and {{ and }} write braces.
func fillTemplate(template string, params map[string]any) string {
	return placeholder.ReplaceAllStringFunc(template, func(match string) string {
		switch match {
		case "{{":
			return "{"
		case "}}":
			return "}"
		}
		// A name the params lack fills nothing, as undefined does in JavaScript.
		value, found := params[match[1:len(match)-1]]
		if !found {
			return ""
		}
		return formatParam(value)
	})
}

func applyMessage(message Message, params map[string]any, info *MessageInfo) string {
	switch m := message.(type) {
	case Template:
		return fillTemplate(string(m), params)
	case MessageFunc:
		return m(params, info)
	}
	return ""
}

func typeName2(value any) string {
	switch value {
	case "string":
		return "a string"
	case "integer":
		return "an integer"
	case "number":
		return "a number"
	case "boolean":
		return "a boolean"
	case "object":
		return "an object"
	case "array":
		return "an array"
	case "primitive":
		return "a string, number, boolean or null"
	}
	return formatParam(value)
}

func subject(path []any) string {
	if len(path) == 0 {
		return "Value"
	}
	return "Value at " + quote(formatPath(path))
}

func items(count any) string {
	if n, ok := number(count); ok && n == 1 {
		return "item"
	}
	return "items"
}

func param(params map[string]any, name string) string {
	value, found := params[name]
	if !found {
		return "undefined"
	}
	return formatParam(value)
}

// defaultMessage is the default wording of each issue, in lint's English.
func defaultMessage(code Code, params map[string]any, path []any) string {
	at := subject(path)
	switch code {
	case CodeType:
		return at + " must be " + typeName2(params["type"]) + " (got " + param(params, "received") + ")."
	case CodeConst:
		return at + " must equal " + stringify(params["const"]) + "."
	case CodeEnum:
		listed, ok := params["titles"].([]any)
		if !ok {
			listed, ok = params["options"].([]any)
		}
		// An option source's lookup knows no list to name.
		if !ok {
			return at + " is not one of its choices."
		}
		names := make([]string, len(listed))
		for index, option := range listed {
			if text, isText := option.(string); isText {
				names[index] = text
			} else {
				names[index] = stringify(option)
			}
		}
		return at + " must be one of " + strings.Join(names, ", ") + "."
	case CodeMinimum:
		return at + " must be at least " + param(params, "minimum") + " (got " + param(params, "value") + ")."
	case CodeMaximum:
		return at + " must be at most " + param(params, "maximum") + " (got " + param(params, "value") + ")."
	case CodeMinLength:
		return at + " must be at least " + param(params, "minLength") + " characters long (got " + param(params, "length") + ")."
	case CodeMaxLength:
		return at + " must be at most " + param(params, "maxLength") + " characters long (got " + param(params, "length") + ")."
	case CodePattern:
		return at + " does not match the expected pattern."
	case CodeFormat:
		if params["format"] == "date-time" {
			return at + " must be a timestamp such as 2026-01-31T09:00:00Z."
		}
		return at + " must be a version such as 1.2.3."
	case CodeMinItems:
		return at + " must have at least " + param(params, "minItems") + " " + items(params["minItems"]) + " (got " + param(params, "count") + ")."
	case CodeMaxItems:
		return at + " must have at most " + param(params, "maxItems") + " " + items(params["maxItems"]) + " (got " + param(params, "count") + ")."
	case CodeUniqueItems:
		return at + " must not repeat items (item " + param(params, "index") + " repeats an earlier one)."
	case CodeRequired:
		return at + " is required."
	case CodeAdditionalProperties:
		return at + " is not allowed."
	case CodeOneOf:
		if matches, _ := number(params["matches"]); matches == 0 {
			return at + " does not match any of the allowed shapes."
		}
		return at + " must match exactly one of the allowed shapes (matched " + param(params, "matches") + ")."
	case CodeRefine:
		return at + " is not valid."
	case CodeRefineError:
		return at + " could not be checked."
	case CodeSchemaNotFound:
		if field, found := params["field"]; found {
			return "Field " + stringify(field) + " was not found in schema " + stringify(params["schema"]) + "."
		}
		return "Schema " + stringify(params["schema"]) + " was not found."
	}
	return at + " is not valid."
}

var listPlaceholder = regexp.MustCompile(`\{(options|titles)\}`)

// usable reports whether a message can word an issue: a template, or a function that is there.
// A nil one is passed over, whether a form or the application brings it.
func usable(message Message) bool {
	if function, isFunction := message.(MessageFunc); isFunction {
		return function != nil
	}
	return message != nil
}

func fits(message Message, listless bool) bool {
	template, isTemplate := message.(Template)
	return !listless || !isTemplate || !listPlaceholder.MatchString(string(template))
}

// chooseMessage gives the message an issue carries, the first of: a check's own
// message, the form's for the field, the schema's from the outside in, an issue
// entry's own, the application's for the code, and the default. A message is
// for the field it names, never for fields inside it.
func chooseMessage(code Code, params map[string]any, at position, from sources, ownMessage string) string {
	if ownMessage != "" {
		return fillTemplate(ownMessage, params)
	}
	// An option source's enum names no list, so a wording that fills one in is passed over.
	_, hasOptions := params["options"]
	_, hasTitles := params["titles"]
	listless := code == CodeEnum && !hasOptions && !hasTitles

	if form := from.form[strings.Join(at.mpath, messageSeparator)][code]; usable(form) && fits(form, listless) {
		return applyMessage(form, params, from.info)
	}
	for _, s := range at.scopes {
		if s.base > len(at.mpath) {
			continue
		}
		messages := navigate(s.messages, at.mpath, s.base)
		if template, ok := messages[string(code)].(string); ok && fits(Template(template), listless) {
			return fillTemplate(template, params)
		}
	}
	if at.own != "" && fits(Template(at.own), listless) {
		return fillTemplate(at.own, params)
	}
	if app := from.app[code]; usable(app) && fits(app, listless) {
		return applyMessage(app, params, from.info)
	}
	return defaultMessage(code, params, at.path)
}
