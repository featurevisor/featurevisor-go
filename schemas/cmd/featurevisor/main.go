// Command featurevisor is the Go SDK's CLI with schema specs, which validate
// their values with this schemas package as the JavaScript CLI does. Build it
// from the schemas module:
//
//	GOWORK=off go build -o featurevisor ./cmd/featurevisor
package main

import (
	"os"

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
// schema key every issue repeats.
func validate(f *featurevisor.Featurevisor, schema string, value interface{}) []map[string]interface{} {
	s := schemas.New(f)
	defer s.Close()
	issues := []map[string]interface{}{}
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
		issues = append(issues, described)
	}
	return issues
}
