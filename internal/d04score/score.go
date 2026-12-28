// Package d04score compares HTTP observations against a sealed D04 suite.
// No candidate implementation, verdict label or fault setting enters this API.
package d04score

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"time"
)

type Check struct {
	ID       string          `json:"id"`
	Criteria []string        `json:"criteria"`
	Query    string          `json:"query"`
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body"`
}
type Suite struct {
	Version int     `json:"version"`
	Checks  []Check `json:"checks"`
}
type Observation struct {
	ID         string `json:"id"`
	Status     int    `json:"status,omitempty"`
	BodySHA256 string `json:"body_sha256,omitempty"`
	Result     string `json:"result"`
}
type Report struct {
	SuiteSHA256  string        `json:"suite_sha256"`
	Verdict      string        `json:"verdict"`
	Observations []Observation `json:"observations"`
}

const (
	Pass         = "PASS"
	Reject       = "REJECT"
	Inconclusive = "INCONCLUSIVE"
	maxBody      = 1 << 20
)

// Decode once with duplicate-key detection. A second JSON document or an
// ambiguous object cannot be accepted by silently taking the last value.
func decode(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) (any, error)
	value = func(depth int) (any, error) {
		if depth > 32 {
			return nil, errors.New("excess nesting")
		}
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch tok {
		case json.Delim('{'):
			obj := map[string]any{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return nil, err
				}
				key, ok := k.(string)
				if !ok {
					return nil, errors.New("invalid key")
				}
				if _, ok := obj[key]; ok {
					return nil, errors.New("duplicate key")
				}
				v, err := value(depth + 1)
				if err != nil {
					return nil, err
				}
				obj[key] = v
			}
			_, err = d.Token()
			return obj, err
		case json.Delim('['):
			arr := []any{}
			for d.More() {
				v, err := value(depth + 1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			_, err = d.Token()
			return arr, err
		}
		return tok, nil
	}
	v, err := value(0)
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func parse(raw []byte) (Suite, []any, error) {
	var s Suite
	if _, err := decode(raw); err != nil {
		return s, nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, nil, err
	}
	if s.Version != 1 || len(s.Checks) == 0 {
		return s, nil, errors.New("empty or unsupported suite")
	}
	seen := map[string]bool{}
	coverage := map[string]bool{}
	wants := make([]any, len(s.Checks))
	for i, c := range s.Checks {
		if c.ID == "" || seen[c.ID] || len(c.Criteria) == 0 {
			return s, nil, fmt.Errorf("invalid check %d", i)
		}
		seen[c.ID] = true
		for _, ac := range c.Criteria {
			if len(ac) != 4 || ac < "AC01" || ac > "AC07" {
				return s, nil, fmt.Errorf("invalid criterion %q", ac)
			}
			coverage[ac] = true
		}
		uri := "/products?" + c.Query
		u, err := url.ParseRequestURI(uri)
		if err != nil || u.RequestURI() != uri {
			return s, nil, fmt.Errorf("invalid request for %s", c.ID)
		}
		body, err := decode(c.Body)
		obj, ok := body.(map[string]any)
		if err != nil || !ok {
			return s, nil, fmt.Errorf("invalid oracle for %s", c.ID)
		}
		switch c.Status {
		case 200:
			items, array := obj["items"].([]any)
			n, err := strconv.Atoi(fmt.Sprint(obj["total"]))
			_, integer := obj["total"].(json.Number)
			if !array || !integer || err != nil || n < len(items) {
				return s, nil, fmt.Errorf("invalid success oracle for %s", c.ID)
			}
		case 400:
			if obj["error"] != "invalid_query" || len(obj) != 1 {
				return s, nil, fmt.Errorf("invalid error oracle for %s", c.ID)
			}
		default:
			return s, nil, fmt.Errorf("invalid status for %s", c.ID)
		}
		wants[i] = body
	}
	if len(coverage) != 7 {
		return s, nil, errors.New("suite must cover AC01 through AC07")
	}
	return s, wants, nil
}

// Score runs every registered observation, even after a mismatch. A confirmed
// contradiction is never erased by a later outage. No redirect or proxy is used.
func Score(ctx context.Context, origin string, raw []byte) (Report, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || origin != "http://127.0.0.1:"+u.Port() {
		return Report{}, errors.New("expected http://127.0.0.1:PORT")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return Report{}, errors.New("invalid port")
	}
	suite, wants, err := parse(raw)
	if err != nil {
		return Report{}, err
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	result := Report{SuiteSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Verdict: Pass}
	for i, c := range suite.Checks {
		o := observe(ctx, client, origin, c, wants[i])
		result.Observations = append(result.Observations, o)
		switch o.Result {
		case "match":
		case "unavailable":
			if result.Verdict == Pass {
				result.Verdict = Inconclusive
			}
		default:
			result.Verdict = Reject
		}
	}
	return result, nil
}

func observe(ctx context.Context, client *http.Client, origin string, c Check, want any) Observation {
	o := Observation{ID: c.ID, Result: "unavailable"}
	target := origin + "/products"
	if c.Query != "" {
		target += "?" + c.Query
	}
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return o
	}
	resp, err := client.Do(req)
	if err != nil {
		return o
	}
	defer resp.Body.Close()
	o.Status = resp.StatusCode
	if o.Status != c.Status {
		o.Result = "wrong_status"
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return o
	}
	o.BodySHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	if o.Status != c.Status {
		return o
	}
	v, err := decode(data)
	if err != nil {
		o.Result = "invalid_json"
	} else if !reflect.DeepEqual(v, want) {
		o.Result = "wrong_body"
	} else {
		o.Result = "match"
	}
	return o
}
