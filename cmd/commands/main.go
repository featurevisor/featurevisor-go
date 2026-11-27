package commands

import (
	"fmt"
	"os"
)

// Main runs the CLI with its arguments, without the program name, for every
// executable built from these commands, such as the schemas module's.
func Main(arguments []string) {
	if len(arguments) < 1 {
		printUsage()
		os.Exit(0)
	}

	command := arguments[0]
	args := arguments[1:]

	switch command {
	case "--help", "-h", "help":
		if len(args) != 0 {
			if command == "help" && len(args) == 1 && (args[0] == "test" || args[0] == "benchmark" || args[0] == "assess-distribution") {
				ParseCLIOptions([]string{"--help"})
				return
			}
			fmt.Fprintln(os.Stderr, "Unexpected help arguments")
			os.Exit(2)
		}
		printUsage()
	case "test":
		RunTest(args)
	case "benchmark":
		RunBenchmark(args)
	case "assess-distribution":
		RunAssessDistribution(args)
	default:
		fmt.Fprintln(os.Stderr, "Unknown command:", command)
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Println("Usage: featurevisor <test|benchmark|assess-distribution> [options]")
	fmt.Println("Use <command> --help for options. Learn more at https://featurevisor.com/docs/sdks/go/")
}
