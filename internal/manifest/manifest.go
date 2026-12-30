// Package manifest reads and updates shipwerk.yml, the file in the root of a
// project's repository that tells about the project: its name, description
// and icon, how its tests run, its changelog, and how to build and run it.
// The last part (service) belongs to the repository: a QA Runner builds each
// commit by it, and Shipwerk never changes it, nor test.guide, which tells
// testers how to test the running app.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// FileName is the manifest's path in the repository.
	FileName = "shipwerk.yml"
	// OldFileName is what it was called while it had only the service
	// section. QA Runner still reads it in commits without a shipwerk.yml.
	OldFileName = "qa-runner.yml"
)

// Meta is what Shipwerk knows about a project and keeps in its manifest.
type Meta struct {
	Name        string
	Description string
	Icon        string // SVG
	TestCmd     string
	Changelog   string
}

// Read returns what a manifest tells. An icon that isn't a plain drawing is
// left out.
func Read(data []byte) (Meta, error) {
	var f struct {
		Project struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
			Icon        string `yaml:"icon"`
		} `yaml:"project"`
		Test struct {
			Command string `yaml:"command"`
		} `yaml:"test"`
		Release struct {
			Changelog string `yaml:"changelog"`
		} `yaml:"release"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Meta{}, fmt.Errorf("%s: %w", FileName, err)
	}
	icon, err := CleanIcon(f.Project.Icon)
	if err != nil {
		icon = ""
	}
	return Meta{Name: strings.TrimSpace(f.Project.Name), Description: strings.TrimSpace(f.Project.Description), Icon: icon,
		TestCmd: strings.TrimSpace(f.Test.Command), Changelog: strings.TrimSpace(f.Release.Changelog)}, nil
}

// maxGuide bounds the testing guide: it goes into agents' prompts.
const maxGuide = 12000

// Guide returns a manifest's test.guide: how to test the running app, for
// whoever writes testing steps and whoever follows them (how to get an
// account, how to bring the app into a given state, what can't be tested).
// The repository writes it; empty without one.
func Guide(data []byte) string {
	var f struct {
		Test struct {
			Guide string `yaml:"guide"`
		} `yaml:"test"`
	}
	if yaml.Unmarshal(data, &f) != nil {
		return ""
	}
	g := strings.TrimSpace(f.Test.Guide)
	if r := []rune(g); len(r) > maxGuide {
		g = string(r[:maxGuide]) + "\n(cut here: too long)"
	}
	return g
}

// HasService tells whether a manifest says how to build and run the project.
func HasService(data []byte) bool {
	var f struct {
		Service yaml.Node `yaml:"service"`
	}
	return yaml.Unmarshal(data, &f) == nil && f.Service.Kind == yaml.MappingNode
}

// Update puts m into a manifest (empty: a new one), keeping everything else
// in it, comments included. Empty fields of m change nothing, and an icon
// the file has stays: people may replace it there. A manifest that says it
// all already is returned as it is.
func Update(data []byte, m Meta) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New(FileName + " is not a YAML mapping")
	}
	if old, err := Read(data); err != nil {
		return nil, err
	} else if old.Icon != "" {
		m.Icon = ""
	}
	changed := false
	if value(root, "version") == nil {
		root.Content = append([]*yaml.Node{scalar("version"), {Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"}}, root.Content...)
		changed = true
	}
	for _, f := range []struct{ section, key, value string }{
		{"project", "name", m.Name}, {"project", "description", m.Description}, {"project", "icon", m.Icon},
		{"test", "command", m.TestCmd}, {"release", "changelog", m.Changelog},
	} {
		if f.value = strings.TrimSpace(f.value); f.value == "" {
			continue
		}
		sec := value(root, f.section)
		if sec == nil || (sec.Kind == yaml.ScalarNode && sec.Tag == "!!null") {
			sec = addSection(root, f.section)
		}
		if sec.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s: %s is not a mapping", FileName, f.section)
		}
		v := value(sec, f.key)
		if v == nil {
			v = scalar("")
			sec.Content = append(sec.Content, scalar(f.key), v)
		} else if v.Kind == yaml.ScalarNode && strings.TrimSpace(v.Value) == f.value {
			continue
		}
		n := scalar(f.value)
		if strings.Contains(f.value, "\n") {
			n.Style, n.Value = yaml.LiteralStyle, f.value+"\n"
		}
		n.HeadComment, n.LineComment, n.FootComment = v.HeadComment, v.LineComment, v.FootComment
		*v = *n
		changed = true
	}
	if !changed {
		return data, nil
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// value returns the value of key in a mapping, or nil.
func value(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// addSection adds an empty section before service, which comes last, or
// makes a section without a value (null) an empty one.
func addSection(root *yaml.Node, name string) *yaml.Node {
	sec := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	at := len(root.Content)
	for i := 0; i+1 < len(root.Content); i += 2 {
		switch root.Content[i].Value {
		case name:
			root.Content[i+1] = sec
			return sec
		case "service":
			at = i
		}
	}
	root.Content = append(root.Content[:at:at], append([]*yaml.Node{scalar(name), sec}, root.Content[at:]...)...)
	return sec
}
