// Command d04probe collects HTTP observations without applying an oracle.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxQueries    = 48
	maxQueryBytes = 512
	maxBody       = 256 << 10
)

type observation struct {
	Query  string `json:"query"`
	Status int    `json:"status"`
	Body   string `json:"body"`
	Error  string `json:"error"`
}

var invalidInput = errors.New("invalid origin or query list")

func validOrigin(origin string) bool {
	raw, ok := strings.CutPrefix(origin, "http://127.0.0.1:")
	port, err := strconv.ParseUint(raw, 10, 16)
	return ok && err == nil && port > 0 && strconv.FormatUint(port, 10) == raw
}

// Keep spelling, duplicate parameters and parameter order exactly as supplied.
func validQuery(q string) bool {
	if len(q) > maxQueryBytes {
		return false
	}
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.ContainsRune("-._~!$&'()*+,;=:@/?", rune(c)):
		case c == '%':
			// Pass malformed percent encodings through to the service. The
			// transport constrains the origin and raw bytes, not query syntax.
		default:
			return false
		}
	}
	return true
}

func readQueries(r io.Reader) ([]string, error) {
	// Allow every ASCII byte to be represented by a six-byte JSON escape.
	const maxInput = 256 << 10
	data, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err != nil || len(data) > maxInput {
		return nil, invalidInput
	}
	var items []any
	if json.Unmarshal(data, &items) != nil || len(items) == 0 || len(items) > maxQueries {
		return nil, invalidInput
	}
	seen := make(map[string]bool, len(items))
	queries := make([]string, len(items))
	for i, v := range items {
		q, ok := v.(string)
		if !ok || !validQuery(q) || seen[q] {
			return nil, invalidInput
		}
		seen[q] = true
		queries[i] = q
	}
	return queries, nil
}

func observe(ctx context.Context, client *http.Client, origin, q string) observation {
	out := observation{Query: q, Error: "unavailable"}
	target := origin + "/products"
	if q != "" {
		target += "?" + q
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return out
	}
	response, err := client.Do(req)
	if err != nil {
		return out
	}
	defer response.Body.Close()
	out.Status = response.StatusCode
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(body) > maxBody || !utf8.Valid(body) {
		return out
	}
	out.Body = string(body)
	out.Error = ""
	return out
}

func run(ctx context.Context, args []string, in io.Reader, writer io.Writer) error {
	flags := flag.NewFlagSet("d04probe", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	origin := flags.String("origin", "", "IPv4 loopback service origin")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !validOrigin(*origin) {
		return invalidInput
	}
	queries, err := readQueries(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	out := make([]observation, len(queries))
	for i, q := range queries {
		out[i] = observe(ctx, client, *origin, q)
	}
	return json.NewEncoder(writer).Encode(out)
}

func main() {
	if run(context.Background(), os.Args[1:], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "d04probe: invalid input or output failure")
		os.Exit(1)
	}
}
