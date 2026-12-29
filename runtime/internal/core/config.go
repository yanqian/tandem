package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Policy struct {
	PreserveDiagnostics bool     `yaml:"preserve_diagnostics,omitempty" json:"preserve_diagnostics,omitempty"`
	LocalEdits          bool     `yaml:"local_edits,omitempty" json:"local_edits,omitempty"`
	SelfHost            bool     `yaml:"self_host,omitempty" json:"self_host,omitempty"`
	CLI                 string   `yaml:"cli,omitempty" json:"cli,omitempty"`
	Target              string   `yaml:"check_target,omitempty" json:"check_target,omitempty"`
	Baseline            string   `yaml:"trusted_head,omitempty" json:"trusted_head,omitempty"`
	Version             int      `yaml:"version"`
	Project             string   `yaml:"project"`
	Model               string   `yaml:"model"`
	Allow               []string `yaml:"allow"`
}

type Criterion struct {
	ID          string `yaml:"id" json:"id"`
	Requirement string `yaml:"requirement" json:"requirement"`
}
type Contract struct {
	Engineering []Criterion `yaml:"-" json:"engineering,omitempty"`
	Files       []string    `yaml:"files,omitempty" json:"files,omitempty"`
	ID          string      `yaml:"id" json:"id"`
	Goal        string      `yaml:"goal" json:"goal"`
	Interface   string      `yaml:"interface" json:"interface"`
	Constraints string      `yaml:"constraints" json:"constraints"`
	Criteria    []Criterion `yaml:"criteria" json:"criteria"`
	Depends     []string    `yaml:"depends" json:"depends"`
}

var identifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,47}$`)
var goName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*\.go$`)
var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func encode(x any) []byte {
	b, err := json.Marshal(x)
	if err != nil {
		panic(err)
	}
	return b
}
func readYAML(path string, value any) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, err
	}
	if len(b) > 65536 || !utf8.Valid(b) {
		return nil, errors.New("expected UTF-8 YAML, at most 64 KiB")
	}
	var root yaml.Node
	if err = yaml.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	_, policy := value.(*Policy)
	if err = noAliases(&root, policy); err != nil {
		return nil, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(b))
	decoder.KnownFields(true)
	if err = decoder.Decode(value); err != nil {
		return nil, err
	}
	if decoder.Decode(&root) != io.EOF {
		return nil, errors.New("expected one YAML document")
	}
	return b, nil
}
func noAliases(n *yaml.Node, policy bool) error {
	if n.Kind == yaml.ScalarNode && n.Tag != "!!str" && !(policy && (n.Tag == "!!int" && n.Value == "1" || n.Tag == "!!bool" && n.Value == "true")) {
		return errors.New("text fields must be YAML strings")
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Tag == "!!merge" {
		return errors.New("use explicit YAML values")
	}
	for _, child := range n.Content {
		if err := noAliases(child, policy); err != nil {
			return err
		}
	}
	return nil
}
func LoadContract(path string) (Contract, error) {
	var c Contract
	if _, err := readYAML(path, &c); err != nil {
		return loadStructuredContract(path)
	}
	return c, c.validate()
}
func (c Contract) validate() error {
	if err := c.checkEngineering(); err != nil {
		return err
	}
	if c.Files != nil {
		if err := validateFiles(c.Files); err != nil {
			return err
		}
	}
	if !identifier.MatchString(c.ID) || strings.TrimSpace(c.Goal) == "" || strings.TrimSpace(c.Interface) == "" || strings.TrimSpace(c.Constraints) == "" || len(c.Criteria) == 0 || len(c.Criteria) > 24 || len(c.Depends) > 32 {
		return errors.New("invalid contract: require ID, goal, interface, constraints and 1..24 criteria")
	}
	seen := map[string]bool{}
	for _, a := range c.Criteria {
		if !identifier.MatchString(a.ID) || seen[a.ID] || strings.TrimSpace(a.Requirement) == "" {
			return errors.New("invalid or duplicate criterion")
		}
		seen[a.ID] = true
	}
	seen = map[string]bool{c.ID: true}
	for _, d := range c.Depends {
		if !identifier.MatchString(d) || seen[d] {
			return errors.New("invalid dependency")
		}
		seen[d] = true
	}
	return nil
}
func (p Policy) allowsDirectory(name string) bool {
	return p.Target == "" || filepath.Dir(name) == p.CLI || p.SelfHost && filepath.Dir(name) == "runtime/internal/core"
}

func (p Policy) validate(project string) error {
	if p.PreserveDiagnostics && !p.SelfHost {
		return errors.New("diagnostic protection requires Tandem self-host")
	}
	if p.SelfHost && (p.CLI != "runtime/cmd/tandem" || p.Target != "check") {
		return errors.New("self-host requires the Tandem CLI and trusted check recipe")
	}
	if p.Project != project || p.Version != 1 || !modelName.MatchString(p.Model) {
		return errors.New("policy must specify this project, version 1, a model and exact permitted Go filenames")
	}
	if p.CLI == "" {
		if p.Target != "" || p.Baseline != "" {
			return errors.New("project options require CLI mode")
		}
		for _, s := range p.Allow {
			if strings.Contains(s, "/") {
				return errors.New("HTTP projects require flat paths")
			}
		}
	} else {
		if (!projectPath.MatchString(p.CLI) && !(p.CLI == "." && p.Target == "")) || !commitName.MatchString(p.Baseline) || (p.Target != "" && !targetName.MatchString(p.Target)) {
			return errors.New("invalid project execution policy")
		}
		for _, s := range p.Allow {
			if !p.allowsDirectory(s) {
				return errors.New("trusted Make target may only modify the CLI package")
			}
		}
	}
	return validateFiles(p.Allow)
}

var projectPath = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*(/[A-Za-z0-9_][A-Za-z0-9_-]*)*$`)
var commitName = regexp.MustCompile(`^[a-f0-9]{40}$`)
var targetName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,50}$`)

func validateFiles(files []string) error {
	if len(files) < 2 || len(files) > 32 {
		return errors.New("require implementation and test files")
	}
	seen := map[string]bool{}
	prod, test := false, false
	for _, s := range files {
		k := strings.ToLower(s)
		if (strings.Contains(s, "/") && !projectPath.MatchString(filepath.Dir(s))) || filepath.Clean(s) != s || !goName.MatchString(filepath.Base(s)) || strings.HasPrefix(filepath.Base(k), "tandem") || seen[k] {
			return fmt.Errorf("invalid permitted filename %q", s)
		}
		seen[k] = true
		if strings.HasSuffix(s, "_test.go") {
			test = true
		} else {
			prod = true
		}
	}
	if !test || !prod {
		return errors.New("permit both implementation and new test files")
	}
	return nil
}
func Locations(dir string) (string, string, error) {
	project, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return "", "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	state := filepath.Join(home, ".local/share/tandem/projects", hash([]byte(project)))
	if strings.HasPrefix(state, project+"/") || strings.HasPrefix(project, state+"/") || project == state || project == "/" {
		return "", "", errors.New("project and private state must be separate")
	}
	return project, state, nil
}
func privateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("private state must be a real 0700 directory without symlinks")
	}
	return nil
}
func Init(project, state, model string, allow []string) error {
	return InitProject(project, state, model, allow, "", "", "", false)
}
func InitProject(project, state, model string, allow []string, entry, target, base string, selfHost bool) error {
	return InitProjectWithEdits(project, state, model, allow, entry, target, base, selfHost, EditOptions{})
}

type EditOptions struct{ Local, PreserveDiagnostics bool }

func InitProjectWithEdits(project, state, model string, allow []string, entry, target, base string, selfHost bool, edits EditOptions) error {
	p := Policy{LocalEdits: edits.Local, PreserveDiagnostics: edits.PreserveDiagnostics, SelfHost: selfHost, Version: 1, Project: project, Model: model, Allow: allow, CLI: entry, Target: target, Baseline: base}
	if err := p.validate(project); err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		return err
	}
	if err := privateDir(state); err != nil {
		return err
	}
	b, err := yaml.Marshal(&p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(state, "config.yaml"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(b); err != nil {
		return err
	}
	return f.Sync()
}
func loadPolicy(project, state string) (Policy, string, error) {
	var p Policy
	if err := privateDir(state); err != nil {
		return p, "", err
	}
	path := filepath.Join(state, "config.yaml")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return p, "", errors.New("initialize project with a private 0600 config.yaml")
	}
	b, err := readYAML(path, &p)
	if err != nil {
		return p, "", err
	}
	return p, hash(b), p.validate(project)
}

// ValidateEnrollment checks a proposed standard Go policy without creating state.
func ValidateEnrollment(project, head, model, entry string, allow []string, files map[string]string) error {
	p := Policy{Version: 1, Project: project, Model: model, CLI: entry, Allow: allow}
	if entry != "" {
		p.Baseline = head
		if err := ValidateWorkspace(files, entry, "", allow, false); err != nil {
			return err
		}
	}
	return p.validate(project)
}
