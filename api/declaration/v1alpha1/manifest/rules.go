package manifest

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

// rules holds, for each CEL rule the CustomResourceDefinitions carry, a Go function that admits
// what the rule admits. A rule with no entry here refuses every object it applies to.
var rules = map[string]func(self any) bool{
	"has(self.ref) != has(self.template)": func(self any) bool {
		object, _ := self.(map[string]any)
		_, ref := object["ref"]
		_, template := object["template"]

		return ref != template
	},
	"self.indexOf('/') <= 253 && self.size() - self.indexOf('/') - 1 <= 253": func(self any) bool {
		ref, _ := self.(string)
		slash := strings.Index(ref, "/")

		return slash <= 253 && len(ref)-slash-1 <= 253
	},
	"!self.endsWith('/.') && !self.endsWith('/..')": func(self any) bool {
		ref, _ := self.(string)

		return !strings.HasSuffix(ref, "/.") && !strings.HasSuffix(ref, "/..")
	},
	"!has(self.pool) || !has(self.placement) || self.placement != 'Dedicated'": func(self any) bool {
		object, _ := self.(map[string]any)
		_, pool := object["pool"]
		placement, _ := object["placement"].(string)

		return !pool || placement != "Dedicated"
	},
	"quantity(string(self.cpu)).isGreaterThan(quantity('0')) && quantity(string(self.memory)).isGreaterThan(quantity('0')) && quantity(string(self.disk)).isGreaterThan(quantity('0'))": func(self any) bool {
		object, _ := self.(map[string]any)
		for _, name := range []string{"cpu", "memory", "disk"} {
			value, err := resource.ParseQuantity(fmt.Sprint(object[name]))
			if err != nil || value.Sign() <= 0 {
				return false
			}
		}

		return true
	},
	"!(has(self.secretRef) && has(self.federated))": func(self any) bool {
		object, _ := self.(map[string]any)
		_, secretRef := object["secretRef"]
		_, federated := object["federated"]

		return !secretRef || !federated
	},
	"!(has(self.secretRef) || has(self.federated)) || has(self.server)": func(self any) bool {
		object, _ := self.(map[string]any)
		_, secretRef := object["secretRef"]
		_, federated := object["federated"]
		_, server := object["server"]

		return !secretRef && !federated || server
	},
	"!has(self.tools) || self.tools.all(t, !has(t.secretRef) || (has(self.secrets) && t.secretRef in self.secrets))": func(self any) bool {
		object, _ := self.(map[string]any)
		tools, _ := object["tools"].([]any)
		secrets, _ := object["secrets"].([]any)
		for _, tool := range tools {
			entry, _ := tool.(map[string]any)
			ref, ok := entry["secretRef"]
			if ok && !slices.Contains(secrets, ref) {
				return false
			}
		}

		return true
	},
	"!self.matches('^https://(([^/:]*[.])?localhost|[^/:]*[.](svc|cluster[.]local|internal))([:/].*)?$')": func(self any) bool {
		text, _ := self.(string)

		return !placeHost.MatchString(text)
	},
	"duration(self.sleepAfter) > duration('0s')": func(self any) bool {
		object, _ := self.(map[string]any)
		text, _ := object["sleepAfter"].(string)
		sleepAfter, err := time.ParseDuration(text)

		return err == nil && sleepAfter > 0
	},
}

// placeHost matches a URL whose host is one of the place's own network: localhost, *.svc,
// *.cluster.local or *.internal.
var placeHost = regexp.MustCompile(`^https://(([^/:]*\.)?localhost|[^/:]*\.(svc|cluster\.local|internal))([:/].*)?$`)

// errNoRule is the refusal of a CEL rule rules does not hold.
var errNoRule = errors.New("the rule has no implementation in this reader")

// checkRules applies each CEL rule the schema attaches to a value present in value.
func checkRules(schema *spec.Schema, value any, path string) []error {
	var problems []error
	validations, _ := schema.Extensions["x-kubernetes-validations"].([]any)
	for _, validation := range validations {
		entry, _ := validation.(map[string]any)
		rule, _ := entry["rule"].(string)
		message, _ := entry["message"].(string)
		admit, known := rules[rule]
		switch {
		case !known:
			problems = append(problems, fmt.Errorf("%s: %q: %w", path, rule, errNoRule))
		case !admit(value):
			problems = append(problems, fmt.Errorf("%s: %s", path, message))
		}
	}
	switch value := value.(type) {
	case map[string]any:
		for name, property := range schema.Properties {
			if child, present := value[name]; present {
				problems = append(problems, checkRules(&property, child, join(path, name))...)
			}
		}
	case []any:
		if schema.Items != nil && schema.Items.Schema != nil {
			for i, item := range value {
				problems = append(problems, checkRules(schema.Items.Schema, item, path+"["+strconv.Itoa(i)+"]")...)
			}
		}
	}

	return problems
}
