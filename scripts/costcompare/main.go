// Command costcompare compares what small requests cost in Copilot AI credits
// when run directly and through a worker. It only reads a measurement file: it
// starts no process, opens no connection and calls no provider.
//
// Usage: go run ./scripts/costcompare FILE
//
// The report is written to stdout as JSON. The exit status is 0 when the
// acceptance gate is met, 1 when it is not met, 2 when it is unproved (always
// for synthetic numbers) and 3 when the file cannot be read. go run turns
// every failure into status 1; build the command to tell them apart.
//
// The file format is the input type in compare.go; testdata holds an example.
// A pair's attempts carry the credits of a cost record (nano_aiu and state),
// every retry and aborted run included.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: costcompare FILE")
		return 3
	}
	file, err := os.Open(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "costcompare:", err)
		return 3
	}
	defer file.Close()

	in, err := parse(file)
	if err != nil {
		fmt.Fprintln(stderr, "costcompare:", err)
		return 3
	}
	result := compare(in)
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		fmt.Fprintln(stderr, "costcompare:", err)
		return 3
	}
	switch result.Acceptance {
	case met:
		return 0
	case notMet:
		return 1
	default:
		return 2
	}
}
