package main

import (
	"fmt"
	"os"
)

// Overridden by the release build's linker flags.
var version = "dev"

func main() {
	switch {
	case len(os.Args) == 1:
		fmt.Println("Usage: acdm [version|help]")
	case len(os.Args) == 2:
		switch os.Args[1] {
		case "version", "--version", "-version":
			fmt.Printf("acdm %s\n", version)
		case "help", "--help", "-h":
			fmt.Println("Usage: acdm [version|help]")
		default:
			usageError()
		}
	default:
		usageError()
	}
}

func usageError() {
	fmt.Fprintln(os.Stderr, "Usage: acdm [version|help]")
	os.Exit(2)
}
