package core

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// Strict structured output requires every field, even when empty. An existing
// path takes replacements only. A new path takes complete content only.
type editProposal struct {
	Files []fileEdit `json:"files"`
}

type fileEdit struct {
	Path         string        `json:"path"`
	BaseSHA256   string        `json:"base_sha256"`
	Content      string        `json:"content"`
	Replacements []replacement `json:"replacements"`
}

type replacement struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// The first M25 pilot used free-form SHA strings. Only its historical
// evidence may use that shape. Never relax the path/digest pair check.
func (s snapshot) validEdits(historical bool) bool {
	return s.ConstrainedEdits == s.Policy.LocalEdits || historical && !s.ConstrainedEdits
}

func editSchema(allow []string, digests map[string]string) obj {
	path, base := str, str
	if len(allow) > 0 {
		var choices []string
		for _, name := range allow {
			// A missing path is new and must use the empty digest.
			choices = append(choices, digests[name])
		}
		slices.Sort(choices)
		path = obj{"type": "string", "enum": allow}
		base = obj{"type": "string", "enum": slices.Compact(choices)}
	}
	return schema(obj{"files": list(schema(obj{
		"path": path, "base_sha256": base, "content": str,
		"replacements": list(schema(obj{"old": str, "new": str})),
	}))})
}

func editGuidance(cli, repair bool) string {
	text := rules + "You are the implementation engineer. Include real loopback HTTP coverage using httptest.NewServer."
	if cli {
		text = cliDeveloper + cliConstraints
	}
	if repair {
		text += " Repair the current candidate using only the confirmed public counterexamples. Each line number is one-based for its corresponding candidate. Fix the defect and add or strengthen persistent regression tests. Preserve every valid assertion. Correct broken tests only when justified by the contract. Never return a previous candidate. The candidate overrides base, including any tests you added. Historical answers are expanded for reference only. Anchor all edits to the CURRENT candidate."
	} else {
		text += " Implement the public contract against base. Include a production change and meaningful persistent regression tests in a NEW allowed _test.go file. Cover positive, negative and edge cases and all engineering constraints."
	}
	return text + ` Existing baseline tests, go.mod and documentation are immutable. Never use a TestTandem name. Return only changed allowed paths, each once. For each existing path copy its exact digest from materials.edit_base_sha256 into base_sha256, set content to "", and supply 1 to 128 replacements. Each old must be a short exact snippet occurring exactly once in that file, including whitespace and tabs. Set new to its replacement. To insert, repeat a unique anchor in new with the added text. All old snippets refer to the same unedited input, must not overlap and cannot be the entire file. Tandem applies edits and runs gofmt. For a NEW path absent from edit_base_sha256 use base_sha256="", replacements=[] and complete content including package and imports.`
}

// The active policy is frozen in the snapshot. Rebuild the same request and
// reapply the recorded edits on replay, before all normal candidate checks.
func (r *run) codingRole(ctx context.Context, step, guidance string, inputs obj, current map[string]string, allow []string, check func(proposal) error) error {
	local := r.s.Policy.LocalEdits
	var safeguards string
	shape := proposalSchema()
	if local {
		cli := r.s.Policy.CLI != ""
		guidance = editGuidance(cli, step != "code")
		if _, ok := inputs["original_instructions"]; ok {
			inputs["original_instructions"] = editGuidance(cli, false)
		}
		digests := map[string]string{}
		for _, path := range allow {
			if src, ok := current[path]; ok {
				digests[path] = hash([]byte(src))
			}
		}
		inputs["edit_base_sha256"] = digests
		if r.s.ConstrainedEdits {
			shape = editSchema(allow, digests)
			safeguards += " Select path and base_sha256 from the allowed values. Match the exact digest to its path. Prefer anchors starting with the first token or indentation on a line. If old starts or ends with a newline, preserve that separator in new so adjacent Go statements cannot join. Check both splice boundaries for valid Go."
		} else {
			shape = editSchema(nil, nil)
		}
	}
	if r.s.Policy.PreserveDiagnostics {
		safeguards += " Preserve existing return statements containing diagnostic(...) in the CLI main.go. Keep their original text and enclosing functions and switch cases."
	}
	if original, ok := inputs["original_instructions"].(string); ok && (!local || r.s.ConstrainedEdits) {
		inputs["original_instructions"] = original + safeguards
	}
	return r.role(ctx, step, guidance+safeguards, inputs, shape, func(raw []byte) error {
		var answer proposal
		if local {
			var err error
			answer, err = expandEdits(raw, current, allow)
			if err != nil {
				return err
			}
		} else if err := exact(raw, &answer); err != nil {
			return err
		}
		return check(answer)
	})
}

func expandEdits(raw []byte, current map[string]string, allow []string) (proposal, error) {
	var edits editProposal
	if err := exact(raw, &edits); err != nil {
		return proposal{}, err
	}
	if len(edits.Files) == 0 || len(edits.Files) > len(allow) {
		return proposal{}, errors.New("invalid edit count")
	}
	var answer proposal
	seen := map[string]bool{}
	for _, f := range edits.Files {
		if !slices.Contains(allow, f.Path) || seen[f.Path] {
			return proposal{}, errors.New("unapproved or duplicate edit path")
		}
		seen[f.Path] = true
		src, exists := current[f.Path]
		content := f.Content
		if exists {
			if f.BaseSHA256 != hash([]byte(src)) || content != "" || len(f.Replacements) == 0 {
				return proposal{}, errors.New("expected replacements bound to the current file")
			}
			var err error
			content, err = applyReplacements(src, f.Replacements)
			if err != nil {
				return proposal{}, err
			}
		} else if f.BaseSHA256 != "" || len(f.Replacements) != 0 || content == "" {
			return proposal{}, errors.New("expected complete new file")
		}
		answer.Files = append(answer.Files, change{f.Path, content})
	}
	return answer, nil
}

func applyReplacements(src string, edits []replacement) (string, error) {
	type span struct {
		start, end int
		text       string
	}
	// Limit search work on untrusted answers independently of file size.
	if len(edits) > 128 {
		return "", errors.New("too many replacements")
	}
	spans := make([]span, 0, len(edits))
	for _, edit := range edits {
		old := edit.Old
		if old == "" || old == src || old == edit.New {
			return "", errors.New("expected changed local snippet")
		}
		i := strings.Index(src, old)
		// Search from i+1 so overlapping occurrences also count.
		if i < 0 || strings.Contains(src[i+1:], old) {
			return "", errors.New("missing or ambiguous snippet")
		}
		spans = append(spans, span{i, i + len(old), edit.New})
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var out strings.Builder
	offset := 0
	for _, s := range spans {
		if s.start < offset {
			return "", errors.New("overlapping replacements")
		}
		out.WriteString(src[offset:s.start])
		out.WriteString(s.text)
		offset = s.end
	}
	out.WriteString(src[offset:])
	if out.String() == src {
		return "", errors.New("unchanged edits")
	}
	return out.String(), nil
}
