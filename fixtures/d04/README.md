# Product catalog

Run the following commands from this directory with Go 1.23 or newer. The service uses only the standard library.

```sh
go test -count=1 ./...
go run .
```

The first line on stdout is the base URL on a free IPv4 loopback port. Request `GET /products` or `GET /products?category=books` at that address. Stop the server with Ctrl-C. Every request rebuilds the same read-only data, so no database setup or reset is needed.

The baseline returns HTTP 200 with a JSON object containing the full `items` array and its `total` count. A product has integer `id`, string `category`, and string `name`. IDs range from 1 through 137 in ascending order. Multiples of five are hidden. The remainder after division by three assigns books (0), games (1), or tools (2). Names are Item followed by a space and the three-digit ID.

An omitted category selects all visible products. An explicit category matches exactly after URL decoding. Empty or unknown categories yield an empty array. A malformed query or repeated category returns HTTP 400 with `{"error":"invalid_query"}`. The baseline has no pagination.

Run `go test -run 'TestCatalog$|TestInvalidQuery' -count=1` for handler tests and `go test -run '^TestCatalogHTTP$' -count=1` for a real loopback HTTP test.
