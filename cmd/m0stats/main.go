// Command m0stats scores a single JSON batch from standard input.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"tandem.local/tandem/internal/benchmark"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: m0stats < batch.json")
		os.Exit(2)
	}
	report, err := benchmark.Score(os.Stdin)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(report)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "m0stats:", err)
		os.Exit(1)
	}
}
