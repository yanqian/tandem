package benchmark

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const single = `{"id":"a","workload":"isolated","difficulty":"Normal","elapsed_ms":300000,"queue_ms":2000,"verified":true,"candidates":1}`

func score(t *testing.T, dev, acc []string) Report {
	t.Helper()
	report, err := Score(strings.NewReader(`{"development":[` + strings.Join(dev, ",") + `],"acceptance":[` + strings.Join(acc, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestNearestRank(t *testing.T) {
	var rows []string
	for i := 0; i < 10; i++ {
		row := strings.Replace(single, `"a"`, fmt.Sprintf("%q", fmt.Sprint(i)), 1)
		switch i {
		case 0:
			row = strings.Replace(row, "true", "false", 1)
		case 1:
			row = strings.Replace(row, "300000", "420000", 1)
		default:
			row = strings.Replace(row, "300000", "240000", 1)
		}
		rows = append(rows, row)
	}
	g := score(t, rows, nil).Development[0]
	if g.Total != 10 || g.Under300 != 8 || g.OnTimeRate != 0.8 || *g.P50 != 240000 || *g.P90 != 420000 || g.Unfinished != 1 || g.FirstRate != 0.9 {
		t.Fatal(g)
	}
	rows[1] = strings.Replace(rows[1], "420000", "null", 1)
	g = score(t, rows, nil).Development[0]
	if g.P90 != nil || g.MissingElapsed != 1 || g.Unverified != 1 || g.Unfinished != 2 {
		t.Fatal(g)
	}
}

func TestTimingBoundariesAndGroups(t *testing.T) {
	second := strings.NewReplacer(`"a"`, `"b"`, "300000", "299999", "2000", "null", `"candidates":1`, `"candidates":2`).Replace(single)
	third := strings.NewReplacer(`"a"`, `"c"`, "isolated", "continuous", "true", "false").Replace(single)
	fourth := strings.NewReplacer(`"a"`, `"d"`, "Normal", "Simple").Replace(single)
	groups := score(t, []string{third, second, single, fourth}, nil).Development
	if len(groups) != 3 || groups[0].Difficulty != "Simple" || groups[2].Workload != "continuous" || groups[2].P50 != nil || groups[2].MeanService != nil {
		t.Fatal(groups)
	}
	g := groups[1]
	if g.Total != 2 || g.Under300 != 1 || g.FirstCorrect != 1 || *g.P50 != 299999 || *g.P90 != 300000 || g.Paired != 1 || *g.MeanQueue != 2000 || *g.MeanService != 298000 {
		t.Fatal(g)
	}
}

func TestAcceptance(t *testing.T) {
	var rows []string
	for _, want := range []string{"PASS", "REJECT", "INCONCLUSIVE"} {
		for _, got := range []string{"PASS", "REJECT", "INCONCLUSIVE", "NO_VERDICT"} {
			rows = append(rows, fmt.Sprintf(`{"id":%q,"expected":%q,"actual":%q,"reason_confirmed":false}`, want+got, want, got))
		}
	}
	rows = append(rows, `{"id":"confirmed","expected":"REJECT","actual":"REJECT","reason_confirmed":true}`)
	a := score(t, nil, rows).Acceptance
	if a.Total != 13 || a.Detected != 1 || a.WrongReason != 1 || *a.DetectionRate != 0.2 || *a.PassRate != 0.25 || *a.FalseRejectRate != 0.25 {
		t.Fatal(a)
	}
	if *a.Matrix["REJECT"] != (Row{5, 1, 2, 1, 1}) || *a.Matrix["INCONCLUSIVE"] != (Row{4, 1, 1, 1, 1}) {
		t.Fatal(a.Matrix)
	}
}

func TestEmpty(t *testing.T) {
	got, err := json.Marshal(score(t, nil, nil))
	if err != nil || !strings.Contains(string(got), `"development":[]`) || !strings.Contains(string(got), `"detection_rate":null`) {
		t.Fatal(string(got), err)
	}
}

func TestInvalidInputs(t *testing.T) {
	valid := `{"development":[` + single + `],"acceptance":[]}`
	cases := []string{"", `{}`, valid + "{}", `{"development":[],"acceptance":null}`, `{"development":[],"acceptance":[],"acceptance":[]}`}
	for _, pair := range [][2]string{
		{single, single + "," + single}, {`"id"`, `"ID"`}, {`"a"`, `""`}, {"isolated", "other"}, {"Normal", "normal"}, {"300000", "2.5"}, {"2000", "300001"}, {"2000", "-1"}, {"true", "null"}, {`"verified":true,`, ""}, {`"queue_ms":2000,`, ""}, {`"candidates":1`, `"candidates":0`},
		{`"acceptance":[]`, `"acceptance":[{"id":"a","expected":"PASS","actual":"INVALID","reason_confirmed":false}]`},
		{`"acceptance":[]`, `"acceptance":[{"id":"a","expected":"NO_VERDICT","actual":"PASS","reason_confirmed":false}]`},
	} {
		cases = append(cases, strings.Replace(valid, pair[0], pair[1], 1))
	}
	for _, input := range cases {
		if _, err := Score(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}
