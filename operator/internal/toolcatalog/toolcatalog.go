// Package toolcatalog is the form of a Bot's tool catalog: the ConfigMap, beside its tool Secret in the
// tool credentials' namespace, that lists the tools the place holds available for the Bot, each with its
// mode and, for a federated tool, the audience its subject is issued for (operator ADR 0103). It holds
// no credential, so the connector reads it where it reads no tool Secret.
package toolcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

const (
	// namePrefix begins every tool catalog's name, which the Bot's UID completes.
	namePrefix = "garam-tools-"
	// DataTools is the data key the catalog is held under, as JSON.
	DataTools = "tools.json"
	// maxCatalog bounds the JSON read: a Bot declares at most 64 tools, each of a name and an audience.
	maxCatalog = 64 << 10
)

// The modes a catalog names. A tool the place holds unavailable is not listed: a garam tool, a
// secretRef tool whose Secret does not opt in, and a federated tool of an audience of the place's own.
const (
	ModeSecretRef = "secretRef"
	ModeFederated = "federated"
)

// uidPattern is a Kubernetes UID's form, which a ConfigMap's name can carry.
var uidPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ErrForm is a ConfigMap that is not of this package's form.
var ErrForm = errors.New("the ConfigMap is not a tool catalog")

// Catalog is the tools a Bot of a namespace, name and UID may use at the place.
type Catalog struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	Tools     []Tool `json:"tools"`
}

// Tool is one tool of a catalog. Audience is a federated tool's alone.
type Tool struct {
	Name     string `json:"name"`
	Mode     string `json:"mode"`
	Audience string `json:"audience,omitempty"`
}

// Name is the tool catalog of the Bot of uid, or "" where uid cannot name one.
func Name(uid string) string {
	if len(uid) > 128 || !uidPattern.MatchString(uid) {
		return ""
	}
	return namePrefix + uid
}

// Encode is the ConfigMap data of catalog.
func Encode(catalog Catalog) (map[string]string, error) {
	encoded, err := json.Marshal(catalog)
	if err != nil {
		return nil, err
	}
	return map[string]string{DataTools: string(encoded)}, nil
}

// Decode is the Catalog data holds, or ErrForm: one that names no Bot, a tool of no name or of a mode
// this package names none of, a federated tool of no audience or another tool of one, or a tool twice.
func Decode(data map[string]string) (Catalog, error) {
	raw := data[DataTools]
	if raw == "" || len(raw) > maxCatalog {
		return Catalog{}, fmt.Errorf("%w: it holds no %s, or one too long", ErrForm, DataTools)
	}
	var catalog Catalog
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return Catalog{}, fmt.Errorf("%w: its %s does not parse", ErrForm, DataTools)
	}
	if catalog.Namespace == "" || catalog.Name == "" || Name(catalog.UID) == "" {
		return Catalog{}, fmt.Errorf("%w: it names no Bot", ErrForm)
	}
	seen := map[string]bool{}
	for _, tool := range catalog.Tools {
		switch {
		case tool.Name == "" || seen[tool.Name]:
			return Catalog{}, fmt.Errorf("%w: a tool of no name, or one listed twice", ErrForm)
		case tool.Mode == ModeFederated && tool.Audience == "":
			return Catalog{}, fmt.Errorf("%w: the federated tool %q names no audience", ErrForm, tool.Name)
		case tool.Mode == ModeSecretRef && tool.Audience != "":
			return Catalog{}, fmt.Errorf("%w: the secretRef tool %q names an audience", ErrForm, tool.Name)
		case tool.Mode != ModeSecretRef && tool.Mode != ModeFederated:
			return Catalog{}, fmt.Errorf("%w: the tool %q is of no mode a catalog names", ErrForm, tool.Name)
		}
		seen[tool.Name] = true
	}
	return catalog, nil
}
