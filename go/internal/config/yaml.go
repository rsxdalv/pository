package config

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/rsxdalv/pository/go/internal/js"
)

// parseYAML decodes a document with the YAML 1.2 core schema, which is what
// the Node `yaml` package uses: yes/no/on/off and 100_000 stay strings.
func parseYAML(data []byte) (any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return nil, nil
	}
	budget := 100000
	return yamlValue(doc.Content[0], &budget, 0)
}

var (
	reInt   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	reOct   = regexp.MustCompile(`^0o[0-7]+$`)
	reHex   = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	reFloat = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
	reInf   = regexp.MustCompile(`^[-+]?\.(inf|Inf|INF)$`)
	reNaN   = regexp.MustCompile(`^\.(nan|NaN|NAN)$`)
)

func yamlValue(n *yaml.Node, budget *int, depth int) (any, error) {
	*budget--
	if *budget < 0 || depth > 100 {
		return nil, errors.New("config: document too large or too deeply aliased")
	}
	switch n.Kind {
	case yaml.AliasNode:
		return yamlValue(n.Alias, budget, depth+1)
	case yaml.MappingNode:
		o := js.New()
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := yamlValue(n.Content[i], budget, depth+1)
			if err != nil {
				return nil, err
			}
			v, err := yamlValue(n.Content[i+1], budget, depth+1)
			if err != nil {
				return nil, err
			}
			key := ""
			if k != nil {
				key = js.ToString(k)
			}
			if _, dup := o.Get(key); dup {
				return nil, fmt.Errorf("Map keys must be unique at line %d", n.Content[i].Line)
			}
			o.Set(key, v)
		}
		return o, nil
	case yaml.SequenceNode:
		a := []any{}
		for _, c := range n.Content {
			v, err := yamlValue(c, budget, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		return a, nil
	case yaml.ScalarNode:
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return n.Value, nil
		}
		if n.Style&yaml.TaggedStyle != 0 && n.Tag == "!!str" {
			return n.Value, nil
		}
		return coreScalar(n.Value), nil
	}
	return nil, fmt.Errorf("config: unsupported YAML node at line %d", n.Line)
}

func coreScalar(s string) any {
	switch s {
	case "", "~", "null", "Null", "NULL":
		return nil
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	}
	switch {
	case reInt.MatchString(s):
		f, _ := strconv.ParseFloat(s, 64)
		return f
	case reOct.MatchString(s):
		n, _ := strconv.ParseUint(s[2:], 8, 64)
		return float64(n)
	case reHex.MatchString(s):
		n, _ := strconv.ParseUint(s[2:], 16, 64)
		return float64(n)
	case reFloat.MatchString(s):
		f, _ := strconv.ParseFloat(s, 64)
		return f
	case reInf.MatchString(s):
		if strings.HasPrefix(s, "-") {
			return math.Inf(-1)
		}
		return math.Inf(1)
	case reNaN.MatchString(s):
		return math.NaN()
	}
	return s
}
