# Release notes

## 4.4.0

Update the SDK and the schemas package together. A release before `blank` accepts an empty text for a required field, and `engines` does not stop a datafile that says `blank` from reaching it, so upgrade every application that validates with these schemas.

Breaking changes:

- A validation's `Value`, and what `Parse` returns, is now the value as the rules read it, where it was always the value you gave. A value they read as it is comes back as it was given, a request struct included. One they change, by leaving out an excluded or blank field, trimming text or dropping the fields of a variant that was not chosen, comes back as the maps and slices the package works with. A value you gave never changes. A result that failed still holds the value you gave.
- A value is read once before any rule sees it, so a field that is `excluded` is not there and never required, a field that says `blank: absent` is not there when it is `nil`, `NaN`, empty or all white space, and text that says `trim: true` has none around it. White space is the set JavaScript trims, which differs from Go's at U+0085 and U+FEFF. Rules, conditions, lookups, checks in code and option sources all see what was read, and a check's `info.Input` is read the same way.
- A schema node with a keyword or a `format` this release does not read now fails every value closed with a `refineError` issue and one `schema_keyword_unsupported` diagnostic, where it was ignored before. `format` reads `date`, `date-time` and `semver`, and any other name, such as `email`, is a project's own `pattern`.
- A `title` that is empty or all white space is no title. An issue about a field with a real `title` is worded in the form's words, such as `Display name must be at least 2 characters long.`, where it named the path and what it found. An untitled field keeps its message.
- A `Constraints` of an `integer` has `Step` of its `multipleOf`, or 1, and `Min` and `Max` follow exclusive limits and the multiple, where `Step` was always 1. A `number` has no `Step`.
- `before` and `after` read a date alone, such as `2026-12-24`, on either side, as midnight UTC. A date alone did not match before, so a condition that relied on that now matches.
- The schemas module's CLI registers its validator with a new signature, `SchemaValidator` taking the paths of the fields a spec expects constraints for and answering a `SchemaChecked`. Only code that wires its own CLI notices.
- `HandleOptions.Refinements` is now `Refine`, as JavaScript's option is named.
- In the experimental schemas package, a mutation whose operation reaches nothing fails its node closed with `refineError` and `schema_mutation_error`, a node whose mutations or `issues` hold conditions the SDK does not know fails closed with `schema_keyword_unsupported` naming the `construct`, form data reads rows in index order numbered from 0 with every row posted kept and no cap on indexes, an `integer` reads only a sign and digits, names with a `__proto__`, `prototype` or `constructor` step are left out, and `FromFormData` takes a context and reads again under mutations. `SchemaValidator` of the CLI takes a fifth argument and `SchemaChecked` an `Excluded` list.
- In the experimental schemas package, a key a path would read otherwise is written quoted in brackets everywhere a path is written, such as `labels["member.joined"]`, so `Issue.Field()`, flattened keys, `Reads()`, `Dependents`, progress and constraints change for such keys. Form data is read in a view of the last reading, row by row and value by value, under the mutations each brings and the variant each chooses, and only a box reads a missing answer as `false`.
- In the experimental schemas package, to match JavaScript, `schemas.ValidationError` is `schemas.Error`, `schemas.Constraints` is `schemas.FieldConstraints`, and `Flatten()` on a result and on the error is `Flattened()`. The main SDK is unchanged by them.
- `HandleOptions.Messages` is now a `map[string]any` in the shape of a schema's messages: a key holding a message is an issue code, and a key holding a map is a field path, so `"address.city"` written out and `"address"` holding `"city"` word the same field. The earlier `map[string]map[Code]Message` still reads when it is a value.

New:

- A package's evaluation reads values with `scope.Read(source)`, the attribute, global variable or feature's variable a condition's `valueFrom` reads, in the same session and with the entry as what asked. It says `false` for a source with no value, and a read that fails fails the whole of `Evaluate` and only itself in `Read`.
- Schemas judge `oneOf` variants, objects told apart by one field, as one object for a value. The field is required, an unknown choice is an `enum` issue, and the fields of other variants are left out.
- A mutation's path can go on past a `schema` reference and changes that use of the schema alone.
- Limits, lengths, counts and an `enum` can be read from an attribute, a variable or a table, with `ifMissing` saying what to do without a value, and so can a field's `default` and an issues entry's `params`.
- New rules `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf` and `dependentRequired`, with issue codes of the same names, and `RenderAsDate` for `format: date`.
- A handle has `Excluded`, `Payload`, `Progress`, `Dependents`, `Version`, `Hash`, `StartingValues` and `FromFormData`, to render a form, show what is left, validate again at the right time, start a form from a saved record and read what a browser posts. `OrderIssues` puts issues in the order of the form.
- Schema specs take `stickyFeatures`, `stickyVariables` and `expectedConstraints`.
- Issues, flattened issues, constraints, options and progress marshal to JSON with JavaScript's names (`formErrors`, `fieldErrors`, `minLength` and the rest), leaving out what is unset, so a front end reads them as it does from a JavaScript server.
- `schemas.FlattenIssues` groups any list of issues, such as the schema's merged with your own, and `OrderIssues` orders them by a handle, as before.
- `schemas.ParseAs[T](handle, value)` validates and decodes what `Parse` answers with into your type through `encoding/json`, with a `*DecodeError` when it does not fit.
- `FromFormData` also takes the raw `application/x-www-form-urlencoded` body as a string or bytes, read in the order posted, and a `map[string][]string`.
- A check may fail with params through `Refinement.Verify`, checks on one place run in order and stop at the first failure, a check's issue on a field only a mutation adds has that field's title, and what checks and option sources name in `Reads` is in `Reads()` and `Dependents`.
- The native test runner fails every case of a spec that lint refuses, which the Node CLI lists with `_test.refusal`, with one error per refusal worded `source, path: message`, without building anything for it, and runs the other specs.
- The module API has `GetGeneration`, a number that grows with every change of the datafile, the context, sticky values or the modules, before any listener hears of it.
- The module API gains an optional `FindUnsupportedCondition(conditions, readers)`, and schema specs take `expectedExcluded` and `minItems` and `maxItems` in `expectedConstraints`.
- `FromFormData` reads ordered pairs, `[][2]string` or `[]schemas.FormPair`, as well as `url.Values`, a raw body and a map of lists, and panics with a message that names them for any other type. A raw body reads bytes that are not UTF-8 as U+FFFD, as `URLSearchParams` does.
- A `Result` writes the JSON Standard Schema does, `{"value": ...}` or `{"issues": [...]}`.
- The schemas section of the README follows the JavaScript page: its sections, its running `signUp`, the Params column, the `RenderAs` table, the translation and bounds paragraphs, and one table of the diagnostics.

Fixes and other changes:

- Conditions written as JSON text may start with white space, as the SDK reads them, for a schema's `Reads` and `Dependents` too.
- `Dependents` of a group, a list or a row lists what reads around it and inside it too, so a check that reads `lines` is a dependent of `lines.0.qty`, and the fields of a group its parent always requires no longer list each other. A field's handle runs a check whose `Reads` all lie inside the field.
- An issue names the mutation that asked for its rule, and a mutation that adds one key to `required` is never named for the others.
- A key the datafile lacks leaves nothing behind, in any cache.
- A field of a view runs the `issues` entries of the objects around it, `WithInput` on a field keeps the view's whole input, and a handle outside a view applies the mutations that read the context alone.
- An optional object left with no values once read is not there, and starting values never start one its parent does not require. `Progress` counts the fields that take a value, an empty list and a value that is no longer a choice are missing, `FieldConstraints` has `MinItems` and `MaxItems`, an item without a title takes its list's, an open object's required key is worded by its own key, and an `enum` issue of a list of consts names the mutation that changed a branch.
- `Version()` is the schema's hash and a digest of what its rules read outside the value, which keeps it when an attribute nothing reads changes and holds no attribute in clear.
- An open object's value issue carries `key` in its params, a lookup keyed by a field with no value waits without an issue or a diagnostic, `readOnly` on an object reaches its fields, a saved optional object that holds no value starts as nothing saved, progress counts a choice a lookup took away as missing, and a missing discriminator names only a mutation that changes the branches.
- A datafile set with the revision of the last changes `Version()` when it changes what the rules read, and `Subscribe` follows the version, a change of context or sticky values included.
- Checks run only for a field the rules have now, a check that reads its own field across rows lists the other rows as dependents, a cancelled context calls no check, and params that are not JSON fail the check closed with `schema_check_error`.
- The native test runner gives each case of a spec lint refuses its own refusals from `_case.refusal`, and schema specs reach a field by its quoted path.
- A datafile set with the revision of the last now replaces what views, handles and diagnostics kept, a `oneOf` whose branches reference other schemas is judged against them at each call, and a field path with an index far past the end of its list is judged on its own rather than growing a list to it.
- Validation is faster, 25 to 45 percent on plain and mutated objects: a package evaluation makes its session and its matcher only when a condition needs one, the instance shares one snapshot of its context, evaluations ask the instance for changes through one value instead of three closures, and the schemas package reuses its run, paths and message info, walks properties in compiled order and counts code points only when the length is near a limit.
- `Progress` lists an object's fields in the order `required` lists them, then those `dependentRequired` brings, then what the fields hold by name, and a `required` issue brought by several keys names the first by name, in order of code points, as in every SDK.
- `FromFormData` reads choices written as constants, such as `oneOf: [{const: 1}, {const: 2}]`, as the numbers or booleans they are, nullable or not, and a list that can be `null` by its name given several times. Both were read as text before, which the field's rules refused.
- A request can no longer decide how long a validation takes. A `oneOf` whose branches lead back to its own schema, a check in code beside many failing rows, a node with many mutations and a form name or field path of thousands of steps are each bounded by the size of what was sent. A name or a path of more than 256 steps is left out of form data, judged on its own and has no dependents.
- A listener registered before the schemas instance reads the new rules from a handle or a view it already holds.
- A whole number that a `float64` would change, such as a large id in a struct or a `json.Number`, comes back from validating as a `json.Number` with every digit, rather than rounded.
- Validating every field of a view reads the view's input once rather than once for each field.
- A schema spec's `expectedConstraints` fails a path that names no field, and `expectedExcluded` walks a value that is not an object by its fields.

## 4.3.0

- Every evaluation has a `Key`, and a package's evaluation has its own `Type` and `Details`.
- A module can set `ObserveEvaluation`, which sees every evaluation the caller gets, errors included, with where it came from and its context. One that panics is reported as `module_observer_error`.
- `AfterEvaluation` runs for a package's evaluations too, such as a schema validation, so a module that changes every evaluation without checking `Type` changes those too.
- The module API's `Evaluate` now answers through every phase, with a callback returning a `PackageAnswer` and an error. What it did before is `Read`, so a package built on the earlier `Evaluate` does not compile until it moves to `Read`. Schemas move with the SDK, so update both together.
- `AfterEvaluation` no longer gets an evaluation a failed dependency, such as a cycle, failed, and one that returns the zero `Evaluation` fails the evaluation.
- When a module's `BeforeEvaluation` panics, none of the phase's changes apply, and the failed evaluation is named as asked. A failed evaluation is otherwise named as a successful one would be, after the feature a module redirected to.
- A dependency read twice in one evaluation is evaluated, and so seen by modules, once, whatever numbers or times the context holds, a nil context included, unless it holds more than 10,000 values or a value the SDK cannot copy.
- A panic with nil fails an evaluation as any panic does, even with `GODEBUG` set to `panicnil=1`.
- A schema validation whose condition fails, such as one reading a dependency cycle, fails the value closed with a `refineError`, where that condition only failed itself before.
- A package evaluation's `evaluation_error` is reported from the instance to every diagnostic handler, the module that asked's own included, which it used to skip. Its `Module` is now empty rather than the calling module's name, as it is in the JavaScript SDK.
- An evaluation that fails while evaluating, such as when a module's `BucketKey` panics, no longer reaches `AfterEvaluation`, and keeps the call's default. A variation or a feature's variable whose flag failed so fails too, with the flag's error and reason `error` where it answered `disabled`, or a variable's `disabledValue`, and one read reports one `evaluation_error`.
- A failed variation or variable returns the call's default whatever failed, a module's `BeforeEvaluation` or `AfterEvaluation`, the evaluation or its dependencies, a global variable's included, and a getter's own recovery of a panic outside the evaluation, on the instance and on a child. The detailed evaluation carries it with reason `error`. Before, only a failure while evaluating gave the default, and the others gave `nil`. A call without a default still gives `nil`, and a failed flag is still `false`.
- A `BeforeEvaluation` that returns the zero `EvaluateOptions` fails the evaluation, naming the module, and a new evaluation an `AfterEvaluation` returns without a `Key` gets the evaluation's before anything sees it.
- An `Evaluation` written as JSON gives its `error` as the error's message, and reads back.
- A module whose name another module is setting up, on another goroutine or in its own `Setup`, is a duplicate at once, and its `Setup` never runs.

## 4.2.0

- Conditions written for a newer release than the SDK, such as an operator, a key or a `valueFrom` source it does not know, fail closed and report `condition_unsupported`, in definitions and in a package's conditions alike.
- A comparison can read its other side through `valueFrom`, from the context, a global variable or a feature's variable, and in a package's conditions from its readers.
- A feature leaf whose `enabled` is text, or whose `variation` is a number, matched as if it were not there. It now does not match.
- A feature's rules reading a variable the feature does not have failed the whole evaluation as a circular dependency. That variable now has no value, so the comparison does not match. A feature reading a variable it has from its own rules is still a cycle.
- A comparison lint refuses, which Core never writes, does not match and never fails the evaluation: the next rule is tried, and `not` around it matches.
