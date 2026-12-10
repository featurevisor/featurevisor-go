# Release notes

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
