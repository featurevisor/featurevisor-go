package main

import (
	"os"

	"github.com/featurevisor/featurevisor-go/v4/cmd/commands"
)

func main() {
	commands.Main(os.Args[1:])
}
