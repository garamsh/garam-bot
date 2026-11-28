//go:build chart

package chart

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// gatewayImage is gatewayValues's model gateway image.
var gatewayImage = "example.com/garam-bot/operator-model-gateway:0123456789ab@sha256:" + strings.Repeat("6", 64)

// gatewayValues run the chart's model gateway for the Pod workspaces (operator ADR 0100): workspaceValues
// without the Pod workspaces' own gateway URL, which the chart then derives.
var gatewayValues = append(slices.DeleteFunc(slices.Clone(workspaceValues), func(arg string) bool {
	return strings.HasPrefix(arg, "--set=workspaces.pod.modelGatewayURL=")
}), "--set=modelGateway.enabled=true", "--set=images.modelGateway="+gatewayImage)

const (
	gatewayName          = releaseName + "-model-gateway"
	gatewayService       = "garam-model-gateway"
	gatewaySigningSecret = "garam-model-gateway-signing-key"
	gatewayServingSecret = "garam-model-gateway-serving"
	gatewayTrust         = "garam-model-gateway-trust"
	gatewayPort          = 8443
	credentialPath       = "/var/run/secrets/garam-model-gateway"
)

// gatewayObjects are the objects of a render the model gateway's names name.
func gatewayObjects(objects []unstructured.Unstructured) []string {
	var found []string
	for _, object := range objects {
		if strings.Contains(object.GetName(), "model-gateway") {
			found = append(found, object.GetKind()+" "+object.GetNamespace()+"/"+object.GetName())
		}
	}
	return found
}

// gatewayArgs are the connector's arguments of the model gateway.
func gatewayArgs(t *testing.T, objects []unstructured.Unstructured) []string {
	t.Helper()
	var found []string
	for _, arg := range workspaceArgs(t, objects) {
		if strings.Contains(arg, "model-gateway") {
			found = append(found, arg)
		}
	}
	connector := named[appsv1.Deployment](t, objects, "Deployment", releaseNamespace, releaseName+"-connector")
	for _, arg := range connector.Spec.Template.Spec.Containers[0].Args {
		if strings.HasPrefix(arg, "--model-gateway-") {
			found = append(found, arg)
		}
	}
	return found
}

func TestChart_RunsTheModelGatewayOnlyWhereItIsOn(t *testing.T) {
	off := render(t, workspaceValues...)
	if found := gatewayObjects(off); len(found) != 0 {
		t.Errorf("with modelGateway off the chart renders %v", found)
	}
	if got := gatewayArgs(t, off); strings.Join(got, " ") != "--pod-model-gateway-url=https://gateway.example" {
		t.Errorf("with modelGateway off the connector's gateway arguments = %v, want the given URL alone", got)
	}

	on := render(t, gatewayValues...)
	want := []string{
		"--pod-model-gateway-url=https://" + gatewayService + "." + releaseNamespace + ".svc",
		"--pod-model-gateway-trust-configmap=" + gatewayTrust,
		"--model-gateway-credential-file=" + credentialPath + "/token",
	}
	if got := gatewayArgs(t, on); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the connector's gateway arguments = %v, want %v", got, want)
	}

	gateway := named[appsv1.Deployment](t, on, "Deployment", releaseNamespace, gatewayName)
	if gateway.Spec.Replicas == nil || *gateway.Spec.Replicas != 2 {
		t.Errorf("the gateway's replicas = %v, want 2", gateway.Spec.Replicas)
	}
	pod := gateway.Spec.Template.Spec
	if pod.ServiceAccountName != gatewayName {
		t.Errorf("the gateway runs as %q, want its own ServiceAccount %s", pod.ServiceAccountName, gatewayName)
	}
	container := pod.Containers[0]
	wantArgs := []string{
		fmt.Sprintf("--listen-address=:%d", gatewayPort),
		"--metrics-address=:8080",
		"--namespace=" + releaseNamespace,
		"--service=" + gatewayService,
		"--serving-secret=" + gatewayServingSecret,
		"--trust-configmap=" + gatewayTrust,
		"--signing-key-secret=" + gatewaySigningSecret,
		"--issuer=" + releaseNamespace + "/" + releaseName + "-connector",
		"--upstream-url=https://api.anthropic.com",
		"--provider-key-file=/etc/garam-model-gateway/provider-key/key",
	}
	if strings.Join(container.Args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("the gateway's arguments = %v, want %v", container.Args, wantArgs)
	}
	if container.Image != gatewayImage {
		t.Errorf("the gateway runs %q, want %q", container.Image, gatewayImage)
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].Secret == nil ||
		pod.Volumes[0].Secret.SecretName != "garam-model-gateway-provider-key" ||
		(pod.Volumes[0].Secret.Optional != nil && *pod.Volumes[0].Secret.Optional) {
		t.Errorf("the gateway's volumes = %+v, want the provider key's Secret alone, not optional", pod.Volumes)
	}

	service := named[corev1.Service](t, on, "Service", releaseNamespace, gatewayService)
	if service.Spec.Type != corev1.ServiceTypeClusterIP || len(service.Spec.Ports) != 1 ||
		service.Spec.Ports[0].Port != 443 || service.Spec.Ports[0].TargetPort.String() != "https" ||
		service.Spec.Selector["app.kubernetes.io/name"] != "model-gateway" {
		t.Errorf("the gateway's Service = %+v, want ClusterIP 443 to the gateway's https port", service.Spec)
	}
}

func TestChart_CreatesTheGatewaysObjectsEmptyAndKeepsThem(t *testing.T) {
	on := render(t, gatewayValues...)
	for _, object := range []struct{ kind, name string }{
		{secretKind, gatewaySigningSecret}, {secretKind, gatewayServingSecret}, {"ConfigMap", gatewayTrust},
	} {
		rendered := named[unstructured.Unstructured](t, on, object.kind, releaseNamespace, object.name)
		if data, found, _ := unstructured.NestedMap(rendered.Object, "data"); found || len(data) > 0 {
			t.Errorf("%s %s is rendered with data %v, which the gateway alone writes", object.kind, object.name, data)
		}
		if policy := rendered.GetAnnotations()["helm.sh/resource-policy"]; policy != "keep" {
			t.Errorf("%s %s's resource policy = %q, want keep", object.kind, object.name, policy)
		}
	}
	if hasSecret(on, "garam-model-gateway-provider-key") {
		t.Error("the chart renders the provider key's Secret, which you create")
	}
}

func TestChart_GrantsTheGatewayItsRightsAloneAndTheConnectorARead(t *testing.T) {
	on := render(t, gatewayValues...)
	all := roles(t, on)
	gateway, ok := all[releaseNamespace+"/"+gatewayName]
	if !ok {
		t.Fatalf("no gateway Role in %s", releaseNamespace)
	}
	want := []string{
		"secrets get [" + gatewaySigningSecret + " " + gatewayServingSecret + "]",
		"secrets update [" + gatewaySigningSecret + " " + gatewayServingSecret + "]",
		"configmaps get [" + gatewayTrust + "]",
		"configmaps update [" + gatewayTrust + "]",
		"pods get []",
	}
	if got := describedRights(gateway.Rules); strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("the gateway's Role grants %v, want %v", got, want)
	}
	for key := range all {
		if strings.HasSuffix(key, "/"+gatewayName) && key != releaseNamespace+"/"+gatewayName {
			t.Errorf("a gateway Role is rendered as %s, outside the release namespace", key)
		}
	}

	gatewayRead := "configmaps get [" + gatewayTrust + "]"
	connector := describedRights(all[releaseNamespace+"/"+releaseName+"-connector"].Rules)
	if !slices.Contains(connector, gatewayRead) {
		t.Errorf("the connector's Role grants %v, without a read of the gateway's roots", connector)
	}
	for _, rule := range connector {
		if strings.Contains(rule, gatewayTrust) && rule != gatewayRead {
			t.Errorf("the connector's Role grants %s, more than a read of the gateway's roots", rule)
		}
	}
	off := describedRights(roles(t, render(t, workspaceValues...))[releaseNamespace+"/"+releaseName+"-connector"].Rules)
	if slices.Contains(off, gatewayRead) {
		t.Error("with modelGateway off the connector may read the gateway's roots")
	}
}

// describedRights describes each rule's verbs as "<resource> <verb> <resourceNames>", in the rule's order.
func describedRights(rules []rbacv1.PolicyRule) []string {
	var described []string
	for _, rule := range rules {
		for _, resource := range rule.Resources {
			for _, verb := range rule.Verbs {
				described = append(described, fmt.Sprintf("%s %s %v", resource, verb, rule.ResourceNames))
			}
		}
	}
	return described
}

// TestChart_LetsNoOtherWorkloadObtainTheConnectorsModelGatewayCredential checks what ADR 0100 holds of
// the issuer: a credential of the connector's ServiceAccount obtains every Bot's model token, so no Role
// grants serviceaccounts/token, by which another could mint one, and no other workload runs under it.
func TestChart_LetsNoOtherWorkloadObtainTheConnectorsModelGatewayCredential(t *testing.T) {
	for name, args := range valueSets {
		t.Run(name, func(t *testing.T) {
			objects := render(t, args...)
			for key, role := range roles(t, objects) {
				for _, rule := range role.Rules {
					if slices.Contains(rule.Resources, "serviceaccounts/token") {
						t.Errorf("Role %s grants %v on serviceaccounts/token", key, rule.Verbs)
					}
				}
			}
			for _, deployment := range typed[appsv1.Deployment](t, objects, "Deployment") {
				account := deployment.Spec.Template.Spec.ServiceAccountName
				if account == releaseName+"-connector" && deployment.Name != releaseName+"-connector" {
					t.Errorf("Deployment %s runs as the connector's ServiceAccount", deployment.Name)
				}
			}
		})
	}
}

func TestChart_GivesTheConnectorAProjectedCredentialOfTheGatewaysAudience(t *testing.T) {
	objects := render(t, gatewayValues...)
	connector := named[appsv1.Deployment](t, objects, "Deployment", releaseNamespace, releaseName+"-connector")
	pod := connector.Spec.Template.Spec
	var projected *corev1.ProjectedVolumeSource
	for _, volume := range pod.Volumes {
		if volume.Name == "model-gateway-credential" {
			projected = volume.Projected
		}
	}
	if projected == nil || len(projected.Sources) != 1 || projected.Sources[0].ServiceAccountToken == nil {
		t.Fatalf("the connector's credential volume = %+v, want one projected ServiceAccount token", projected)
	}
	token := projected.Sources[0].ServiceAccountToken
	if token.Audience != "garam-model-gateway" || token.Path != "token" ||
		token.ExpirationSeconds == nil || *token.ExpirationSeconds != 600 {
		t.Errorf("the connector's credential = %+v, want the audience garam-model-gateway for 600 s at token", token)
	}
	mounted := false
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.Name == "model-gateway-credential" && mount.MountPath == credentialPath && mount.ReadOnly {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("the credential is not mounted read-only at %s: %+v", credentialPath, pod.Containers[0].VolumeMounts)
	}
}

// gatewayPeer is the egress rule to the gateway's Pods, as egress describes it.
var gatewayPeer = fmt.Sprintf(
	"map[kubernetes.io/metadata.name:%s]/map[app.kubernetes.io/instance:%s app.kubernetes.io/name:model-gateway] TCP/%d",
	releaseNamespace, releaseName, gatewayPort)

func TestChart_AdmitsTheConnectorAndThePodWorkspacesToTheGatewayAlone(t *testing.T) {
	on := render(t, gatewayValues...)
	gateway := policy(t, on, "model-gateway")
	if len(gateway.Spec.Ingress) != 1 {
		t.Fatalf("the gateway admits %d ingress rules, want 1", len(gateway.Spec.Ingress))
	}
	rule := gateway.Spec.Ingress[0]
	if len(rule.Ports) != 1 || rule.Ports[0].Port.IntValue() != gatewayPort {
		t.Errorf("the gateway admits ports %+v, want %d alone", rule.Ports, gatewayPort)
	}
	if len(rule.From) != 2 {
		t.Fatalf("the gateway admits %d peers, want the connector and the Pod workspaces", len(rule.From))
	}
	connectorPeer, workspacePeer := rule.From[0], rule.From[1]
	if connectorPeer.NamespaceSelector == nil || connectorPeer.PodSelector == nil ||
		connectorPeer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != releaseNamespace ||
		connectorPeer.PodSelector.MatchLabels["app.kubernetes.io/name"] != "connector" {
		t.Errorf("the gateway's first peer = %+v, want the connector's Pods", connectorPeer)
	}
	if workspacePeer.NamespaceSelector == nil || workspacePeer.PodSelector == nil ||
		workspacePeer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != workspaceNamespace ||
		fmt.Sprint(workspacePeer.PodSelector.MatchExpressions) != "[{garam-bot.garam.sh/workspace Exists []}]" {
		t.Errorf("the gateway's second peer = %+v, want the workspace namespace's workspace Pods", workspacePeer)
	}
	wantEgress := []string{"0.0.0.0/0[] TCP/443", dnsEgress, apiEgress}
	if got := egress(gateway.Spec.Egress); strings.Join(got, "; ") != strings.Join(wantEgress, "; ") {
		t.Errorf("the gateway's egress = %v, want %v", got, wantEgress)
	}

	if got := egress(policy(t, on, "connector").Spec.Egress); !slices.Contains(got, gatewayPeer) {
		t.Errorf("the connector's egress = %v, without the gateway's Pods", got)
	}
	off := render(t, workspaceValues...)
	if got := egress(policy(t, off, "connector").Spec.Egress); slices.Contains(got, gatewayPeer) {
		t.Errorf("with modelGateway off the connector's egress = %v, with the gateway's Pods", got)
	}

	metrics := policy(t, render(t, append(slices.Clone(gatewayValues), "--set=metrics.enabled=true",
		`--set-json=metrics.from=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}}}]`)...),
		"model-gateway")
	if len(metrics.Spec.Ingress) != 2 || metrics.Spec.Ingress[1].Ports[0].Port.IntValue() != 8080 {
		t.Errorf("with metrics on the gateway admits %+v, want its metrics port from the named peers", metrics.Spec.Ingress)
	}
}

func TestChart_GivesThePodWorkspacesEgressToTheGatewayAlone(t *testing.T) {
	on := render(t, gatewayValues...)
	peer := named[networkingv1.NetworkPolicy](t, on, "NetworkPolicy", workspaceNamespace,
		releaseName+"-workspaces-model-gateway")
	if fmt.Sprint(peer.Spec.PolicyTypes) != "[Egress]" {
		t.Errorf("the workspaces' peer rule governs %v, want [Egress] alone, so it narrows no ingress", peer.Spec.PolicyTypes)
	}
	if fmt.Sprint(peer.Spec.PodSelector.MatchExpressions) != "[{garam-bot.garam.sh/workspace Exists []}]" ||
		len(peer.Spec.PodSelector.MatchLabels) != 0 {
		t.Errorf("the workspaces' peer rule selects %+v, want every workspace Pod", peer.Spec.PodSelector)
	}
	if got := egress(peer.Spec.Egress); strings.Join(got, "; ") != gatewayPeer {
		t.Errorf("the workspaces' peer rule admits %v, want %s alone", got, gatewayPeer)
	}
}

func TestChart_SendsTheConnectorToTheIssuersOutsideTheChart(t *testing.T) {
	args := append(slices.Clone(naruWorkspaceValues),
		`--set-json=connector.issuers.egress=[{"cidr":"10.50.0.0/24","port":443}]`)
	got := egress(policy(t, render(t, args...), "connector").Spec.Egress)
	if !slices.Contains(got, "10.50.0.0/24[] TCP/443") {
		t.Errorf("the connector's egress = %v, without connector.issuers.egress", got)
	}
}

func TestChart_RefusesAnIncompleteModelGateway(t *testing.T) {
	if _, err := template(t, gatewayValues...); err != nil {
		t.Fatalf("control: helm template with the gateway on: %v", err)
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"without the workspaces": {
			[]string{"--set=modelGateway.enabled=true", "--set=images.modelGateway=" + gatewayImage},
			"modelGateway.enabled needs the bots' workspaces",
		},
		"beside another Pod gateway URL": {
			[]string{"--set=workspaces.pod.modelGatewayURL=https://gateway.example"},
			"workspaces.pod.modelGatewayURL is set where modelGateway is enabled",
		},
		"without the provider key's Secret": {
			[]string{"--set=modelGateway.providerKey.secret="},
			"modelGateway.providerKey.secret is required",
		},
		"without the provider's egress": {
			[]string{"--set-json=modelGateway.upstream.egress=[]"},
			"modelGateway.upstream.egress is required",
		},
		"with an image not pinned by digest": {
			[]string{"--set=images.modelGateway=example.com/garam-bot/operator-model-gateway:0123456789ab"},
			"must be <repository>:<tag>@sha256:<digest>",
		},
		"with an issuer of no cidr": {
			[]string{`--set-json=connector.issuers.egress=[{"port":443}]`},
			"each connector.issuers.egress entry needs a cidr",
		},
	} {
		t.Run(name, func(t *testing.T) {
			args := append(slices.Clone(gatewayValues), c.args...)
			if name == "without the workspaces" {
				args = c.args
			}
			_, err := template(t, args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("helm template = %v, want %q", err, c.want)
			}
		})
	}
}
