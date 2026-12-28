// d04score is an operator tool. Never copy it or the scoring suite into a candidate.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"tandem.local/tandem/internal/d04score"
)

func main() {
	suite := flag.String("suite", "", "private suite file")
	origin := flag.String("origin", "", "candidate loopback HTTP origin")
	flag.Parse()
	raw, err := os.ReadFile(*suite)
	if err != nil {
		fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := d04score.Score(ctx, *origin, raw)
	if err != nil {
		fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fatal(err)
	}
	switch report.Verdict {
	case d04score.Reject:
		os.Exit(1)
	case d04score.Inconclusive:
		os.Exit(2)
	}
}
func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(3)
}
