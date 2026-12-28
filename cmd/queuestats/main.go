// Command queuestats summarizes the pre-registered three-arrival pilot.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"tandem.local/tandem/internal/benchmark"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: queuestats < observations.json")
		os.Exit(2)
	}
	report, err := benchmark.ScoreQueue(os.Stdin)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(report)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "queuestats:", err)
		os.Exit(1)
	}
}
