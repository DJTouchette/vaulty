package main

import (
	"fmt"
	"os"

	"github.com/djtouchette/vaulty/internal/cli"
)

var version = "dev"

func main() {
	root := cli.NewRootCmd(version)
	root.SilenceErrors = true // printed once, below
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
