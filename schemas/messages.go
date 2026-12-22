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
	// listTitle is the title of the nearest list, which an item without a title of its own takes.
	listTitle string
	// valueKey is, for a value of an open object, its key, which every issue about the value carries in its params.
	valueKey string
}

// sources are what wording an instance and a form bring, for one validation.
type sources struct {
	// form holds a form's messages by message path, joined.
	form map[string]map[Code]Message
	app  map[Code]Message
	info *MessageInfo
}

const messageSeparator = "\x1f"

// formMessages reads a form's messages as a schema's are written: a key holding a message is an issue
// code, and a key holding a map is a field path, read as Field reads one, so "address.city" written out
// and {"address": {"city": ...}} nested word the same field. Messages come out by the joined message path.
func formMessages(messages map[string]any) map[string]map[Code]Message {
	byPath := map[string]map[Code]Message{}
	collectMessages(byPath, nil, messages, 0)
	return byPath
}

// maxMessageDepth bounds how deep a form's messages nest, which an application writes and not a request.
const maxMessageDepth = 64

func asMessage(value any) (Message, bool) {
	switch m := value.(type) {
	case Template:
		return m, true
	case MessageFunc:
		return m, true
	case string:
		return Template(m), true
	case func(map[string]any, *MessageInfo) string:
		return MessageFunc(m), true
	}
	return nil, false
}

func collectMessages(byPath map[string]map[Code]Message, at []string, messages any, depth int) {
	put := func(code string, message Message) {
		key := strings.Join(at, messageSeparator)
		if byPath[key] == nil {
			byPath[key] = map[Code]Message{}
		}
		byPath[key][Code(code)] = message
	}
	descend := func(field string, inner any) {
		if depth < maxMessageDepth {
			collectMessages(byPath, append(append([]string{}, at...), messagePath(field)...), inner, depth+1)
		}
	}
	switch entries := messages.(type) {
	case map[string]any:
		for key, value := range entries {
			if message, isMessage := asMessage(value); isMessage {
				put(key, message)
			} else {
				descend(key, value)
			}
		}
	case map[string]Message:
		for key, message := range entries {
			put(key, message)
		}
	case map[string]string:
		for key, message := range entries {
			put(key, Template(message))
		}
	case map[Code]Message:
		for code, message := range entries {
			put(string(code), message)
		}
	case map[string]map[Code]Message:
		for field, inner := range entries {
			descend(field, inner)
		}
	case map[string]map[string]any:
		for field, inner := range entries {
			descend(field, inner)
		}
	}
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

// withArticle names a type as a default message does, such as "an integer".
func withArticle(value any) string {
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

func characters(count any) string {
	if n, ok := number(count); ok && n == 1 {
		return "character"
	}
	return "characters"
}

func param(params map[string]any, name string) string {
	value, found := params[name]
	if !found {
		return "undefined"
	}
	return formatParam(value)
}

// choices gives the choices an enum names, as for an option source or a list read from a table with
// no entry: their titles when every one has one, since those are what a person picks from.
func choices(params map[string]any) (string, bool) {
	listed, ok := params["titles"].([]any)
	if !ok {
		listed, ok = params["options"].([]any)
	}
	if !ok || len(listed) == 0 {
		return "", false
	}
	names := make([]string, len(listed))
	for index, option := range listed {
		if text, isText := option.(string); isText {
			names[index] = text
		} else {
			names[index] = stringify(option)
		}
	}
	return strings.Join(names, ", "), true
}

// kindNames say what a value of each type is to someone filling in a form.
var kindNames = map[string]string{
	"string": "text", "integer": "a whole number", "number": "a number", "boolean": "yes or no",
}

var formatNames = map[string]string{
	"date":      "a date such as 2026-01-31",
	"date-time": "a timestamp such as 2026-01-31T09:00:00Z",
	"semver":    "a version such as 1.2.3",
}

func formatName(params map[string]any) string {
	name, _ := params["format"].(string)
	if text, found := formatNames[name]; found {
		return text
	}
	return "undefined"
}

// titledMessage gives the default wording for a field that has a title: what is wrong, in the words
// of the form it is in. What was found stays in the issue's params, since whoever typed it can see
// it. It says false for a code it has no wording for.
func titledMessage(title string, code Code, params map[string]any) (string, bool) {
	switch code {
	case CodeType:
		kind, _ := params["type"].(string)
		if text, found := kindNames[kind]; found {
			return title + " must be " + text + ".", true
		}
		return title + " is not valid.", true
	case CodeConst:
		// A box that has to be ticked.
		if params["const"] == true {
			return title + " is required.", true
		}
		return title + " must be " + param(params, "const") + ".", true
	case CodeEnum:
		if names, ok := choices(params); ok {
			return title + " must be one of " + names + ".", true
		}
		return title + " is not one of its choices.", true
	case CodeMinimum:
		return title + " must be at least " + param(params, "minimum") + ".", true
	case CodeMaximum:
		return title + " must be at most " + param(params, "maximum") + ".", true
	case CodeExclusiveMinimum:
		return title + " must be more than " + param(params, "exclusiveMinimum") + ".", true
	case CodeExclusiveMaximum:
		return title + " must be less than " + param(params, "exclusiveMaximum") + ".", true
	case CodeMultipleOf:
		return title + " must be a multiple of " + param(params, "multipleOf") + ".", true
	case CodeMinLength:
		return title + " must be at least " + param(params, "minLength") + " " + characters(params["minLength"]) + " long.", true
	case CodeMaxLength:
		return title + " must be at most " + param(params, "maxLength") + " " + characters(params["maxLength"]) + " long.", true
	case CodePattern:
		return title + " is not in the expected format.", true
	case CodeFormat:
		return title + " must be " + formatName(params) + ".", true
	case CodeMinItems:
		return title + " must have at least " + param(params, "minItems") + " " + items(params["minItems"]) + ".", true
	case CodeMaxItems:
		return title + " must have at most " + param(params, "maxItems") + " " + items(params["maxItems"]) + ".", true
	case CodeUniqueItems:
		return title + " must not have the same item twice.", true
	case CodeRequired:
		return title + " is required.", true
	case CodeOneOf, CodeRefine:
		return title + " is not valid.", true
	case CodeRefineError:
		return title + " could not be checked.", true
	}
	return "", false
}

// defaultMessage is the default wording of each issue: a titled field's own, or else lint's English,
// which names the path and what was found for whoever wrote the code.
func defaultMessage(code Code, params map[string]any, path []any, mpath []string) string {
	// A schema's own title names the whole form, not a field in it.
	if title, isText := params["title"].(string); isText && len(mpath) > 0 && trimmed(title) != "" {
		if titled, found := titledMessage(title, code, params); found {
			return titled
		}
	}
	at := subject(path)
	switch code {
	case CodeType:
		return at + " must be " + withArticle(params["type"]) + " (got " + param(params, "received") + ")."
	case CodeConst:
		return at + " must equal " + stringify(params["const"]) + "."
	case CodeEnum:
		if names, ok := choices(params); ok {
			return at + " must be one of " + names + "."
		}
		// An option source's lookup knows no list to name.
		return at + " is not one of its choices."
	case CodeMinimum:
		return at + " must be at least " + param(params, "minimum") + " (got " + param(params, "value") + ")."
	case CodeMaximum:
		return at + " must be at most " + param(params, "maximum") + " (got " + param(params, "value") + ")."
	case CodeExclusiveMinimum:
		return at + " must be more than " + param(params, "exclusiveMinimum") + " (got " + param(params, "value") + ")."
	case CodeExclusiveMaximum:
		return at + " must be less than " + param(params, "exclusiveMaximum") + " (got " + param(params, "value") + ")."
	case CodeMultipleOf:
		return at + " must be a multiple of " + param(params, "multipleOf") + " (got " + param(params, "value") + ")."
	case CodeMinLength:
		return at + " must be at least " + param(params, "minLength") + " " + characters(params["minLength"]) + " long (got " + param(params, "length") + ")."
	case CodeMaxLength:
		return at + " must be at most " + param(params, "maxLength") + " " + characters(params["maxLength"]) + " long (got " + param(params, "length") + ")."
	case CodePattern:
		return at + " does not match the expected pattern."
	case CodeFormat:
		return at + " must be " + formatName(params) + "."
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

	if len(from.form) > 0 {
		if form := from.form[strings.Join(at.mpath, messageSeparator)][code]; usable(form) && fits(form, listless) {
			return applyMessage(form, params, from.info)
		}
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
	return defaultMessage(code, params, at.path, at.mpath)
}
