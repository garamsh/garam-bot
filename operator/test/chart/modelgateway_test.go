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
}), "--set=modelGateway.enabled=true", "--set=modelGateway.namespace="+gatewayNamespace,
	"--set=images.modelGateway="+gatewayImage)

const (
	// gatewayNamespace is gatewayValues's model gateway namespace.
	gatewayNamespace     = "garam-model-gateway"
	gatewayName          = releaseName + "-model-gateway"
	gatewayService       = "garam-model-gateway"
	gatewaySigningSecret = "garam-model-gateway-signing-key"
	gatewayServingSecret = "garam-model-gateway-serving"
	gatewayTrust         = "garam-model-gateway-trust"
	gatewayPort          = 8443
	gatewayIssuePort     = 8444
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

func TestChart_RunsTheModelGatewayInANamespaceOfItsOwn(t *testing.T) {
	on := render(t, gatewayValues...)
	namespace := named[corev1.Namespace](t, on, "Namespace", "", gatewayNamespace)
	if got := namespace.Labels["pod-security.kubernetes.io/enforce"] + " " +
		namespace.Annotations["helm.sh/resource-policy"]; got != "restricted keep" {
		t.Errorf("the gateway's Namespace = %+v, want PodSecurity restricted, kept on uninstall", namespace.ObjectMeta)
	}
	// Beside its namespace, the gateway's one Role in the release namespace and the workspaces' peer rule.
	elsewhere := []string{
		"Namespace /" + gatewayNamespace,
		"Role " + releaseNamespace + "/" + gatewayName + "-pods",
		"RoleBinding " + releaseNamespace + "/" + gatewayName + "-pods",
		"NetworkPolicy " + workspaceNamespace + "/" + releaseName + "-workspaces-model-gateway",
	}
	for _, found := range gatewayObjects(on) {
		if !strings.Contains(found, " "+gatewayNamespace+"/") && !slices.Contains(elsewhere, found) {
			t.Errorf("%s is rendered outside the gateway's namespace", found)
		}
	}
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
	host := gatewayService + "." + gatewayNamespace + ".svc"
	want := []string{
		"--pod-model-gateway-url=https://" + host,
		fmt.Sprintf("--pod-model-gateway-issue-url=https://%s:%d", host, gatewayIssuePort),
		"--pod-model-gateway-trust-configmap=" + gatewayNamespace + "/" + gatewayTrust,
		"--model-gateway-credential-file=" + credentialPath + "/token",
	}
	if got := gatewayArgs(t, on); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the connector's gateway arguments = %v, want %v", got, want)
	}

	gateway := named[appsv1.Deployment](t, on, "Deployment", gatewayNamespace, gatewayName)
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
		fmt.Sprintf("--issue-address=:%d", gatewayIssuePort),
		"--metrics-address=:8080",
		"--namespace=" + gatewayNamespace,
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

	ports := map[string]int32{}
	for _, port := range container.Ports {
		ports[port.Name] = port.ContainerPort
	}
	if fmt.Sprint(ports) != fmt.Sprintf("map[https:%d issue:%d]", gatewayPort, gatewayIssuePort) {
		t.Errorf("the gateway's ports = %v, want https %d and issue %d", ports, gatewayPort, gatewayIssuePort)
	}
	probe := container.ReadinessProbe
	if probe == nil || probe.TCPSocket == nil || probe.TCPSocket.Port.String() != "https" || probe.PeriodSeconds != 5 {
		t.Errorf("the gateway's readiness probe = %+v, want a TCP probe of its https port every 5 s", probe)
	}

	service := named[corev1.Service](t, on, "Service", gatewayNamespace, gatewayService)
	described := make([]string, 0, len(service.Spec.Ports))
	for _, port := range service.Spec.Ports {
		described = append(described, fmt.Sprintf("%s %d>%s", port.Name, port.Port, port.TargetPort.String()))
	}
	if service.Spec.Type != corev1.ServiceTypeClusterIP ||
		service.Spec.Selector["app.kubernetes.io/name"] != "model-gateway" ||
		strings.Join(described, ", ") != fmt.Sprintf("https 443>https, issue %d>issue", gatewayIssuePort) {
		t.Errorf("the gateway's Service = %+v, want ClusterIP 443 to its https port and %d to its issue port",
			service.Spec, gatewayIssuePort)
	}
}

func TestChart_CreatesTheGatewaysObjectsEmptyAndKeepsThem(t *testing.T) {
	on := render(t, gatewayValues...)
	for _, object := range []struct{ kind, name string }{
		{secretKind, gatewaySigningSecret}, {secretKind, gatewayServingSecret}, {"ConfigMap", gatewayTrust},
	} {
		rendered := named[unstructured.Unstructured](t, on, object.kind, gatewayNamespace, object.name)
		if data, found, _ := unstructured.NestedMap(rendered.Object, "data"); found || len(data) > 0 {
			t.Errorf("%s %s is rendered with data %v, which the gateway alone writes", object.kind, object.name, data)
		}
		if policy := rendered.GetAnnotations()["helm.sh/resource-policy"]; policy != "keep" {
			t.Errorf("%s %s's resource policy = %q, want keep", object.kind, object.name, policy)
		}
	}
	for _, object := range on {
		if object.GetKind() == secretKind && object.GetName() == "garam-model-gateway-provider-key" {
			t.Error("the chart renders the provider key's Secret, which you create")
		}
	}
}

func TestChart_GrantsTheGatewayItsRightsAloneAndTheConnectorARead(t *testing.T) {
	on := render(t, gatewayValues...)
	all := roles(t, on)
	want := map[string][]string{
		gatewayNamespace + "/" + gatewayName: {
			"secrets get [" + gatewaySigningSecret + " " + gatewayServingSecret + "]",
			"secrets update [" + gatewaySigningSecret + " " + gatewayServingSecret + "]",
			"configmaps get [" + gatewayTrust + "]",
			"configmaps update [" + gatewayTrust + "]",
		},
		releaseNamespace + "/" + gatewayName + "-pods":                    {"pods get []"},
		gatewayNamespace + "/" + releaseName + "-connector-model-gateway": {"configmaps get [" + gatewayTrust + "]"},
	}
	for key, rights := range want {
		role, ok := all[key]
		if !ok {
			t.Errorf("no Role %s", key)
			continue
		}
		if got := describedRights(role.Rules); strings.Join(got, ", ") != strings.Join(rights, ", ") {
			t.Errorf("Role %s grants %v, want %v", key, got, rights)
		}
	}
	for key := range all {
		if _, ok := want[key]; !ok && strings.HasPrefix(key, gatewayNamespace+"/") {
			t.Errorf("Role %s is rendered in the gateway's namespace", key)
		}
	}
	bindings := map[string]string{}
	for _, binding := range typed[rbacv1.RoleBinding](t, on, "RoleBinding") {
		for _, subject := range binding.Subjects {
			bindings[binding.Namespace+"/"+binding.RoleRef.Name] += subject.Namespace + "/" + subject.Name + " "
		}
	}
	gatewayAccount, connectorAccount := gatewayNamespace+"/"+gatewayName, releaseNamespace+"/"+releaseName+"-connector"
	for key, subject := range map[string]string{
		gatewayNamespace + "/" + gatewayName:                              gatewayAccount,
		releaseNamespace + "/" + gatewayName + "-pods":                    gatewayAccount,
		gatewayNamespace + "/" + releaseName + "-connector-model-gateway": connectorAccount,
	} {
		if strings.TrimSpace(bindings[key]) != subject {
			t.Errorf("Role %s is bound to %q, want %s alone", key, bindings[key], subject)
		}
	}
	for _, rule := range describedRights(all[releaseNamespace+"/"+releaseName+"-connector"].Rules) {
		if strings.Contains(rule, "model-gateway") {
			t.Errorf("the connector's Role in the release namespace grants %s", rule)
		}
	}
}

// TestChart_GivesNoProgramButTheGatewayARightOverItsKeysOrRoots checks what ADR 0100 decision 8 holds:
// with the gateway on, no Role but the gateway's own grants a right in its namespace beyond the
// connector's read of its roots, none names the provider key's Secret, none grants secrets without
// naming them where the provider key could lie, and none in the release namespace lets a workload be
// made there, which could run as the connector and take its credential.
func TestChart_GivesNoProgramButTheGatewayARightOverItsKeysOrRoots(t *testing.T) {
	for name, args := range valueSets {
		if !slices.Contains(args, "--set=modelGateway.enabled=true") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			for key, role := range roles(t, render(t, args...)) {
				for _, rule := range role.Rules {
					if slices.Contains(rule.ResourceNames, "garam-model-gateway-provider-key") {
						t.Errorf("Role %s names the provider key's Secret", key)
					}
					if slices.Contains(rule.Resources, "secrets") && len(rule.ResourceNames) == 0 &&
						(role.Namespace == gatewayNamespace || role.Namespace == releaseNamespace) {
						t.Errorf("Role %s grants %v on every Secret", key, rule.Verbs)
					}
				}
				for _, rule := range role.Rules {
					made := slices.ContainsFunc(rule.Resources, func(resource string) bool {
						return slices.Contains(workloads, resource)
					})
					if role.Namespace == releaseNamespace && made && slices.ContainsFunc(rule.Verbs, func(verb string) bool {
						return !slices.Contains(readVerbs, verb)
					}) {
						t.Errorf("Role %s grants %v on %v in the release namespace", key, rule.Verbs, rule.Resources)
					}
				}
				if role.Namespace == gatewayNamespace && role.Name != gatewayName &&
					strings.Join(describedRights(role.Rules), ", ") != "configmaps get ["+gatewayTrust+"]" {
					t.Errorf("Role %s grants %v in the gateway's namespace", key, describedRights(role.Rules))
				}
			}
		})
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

// overlapRefusal is the chart's refusal of a gateway namespace another's is.
const overlapRefusal = "is the release namespace, a watched one or the workspace namespace"

// workloads are the resources a Pod is made through.
var workloads = []string{
	string(corev1.ResourcePods), "deployments", "statefulsets", "daemonsets", "replicasets", "jobs", "cronjobs",
}

// gatewayPeer and gatewayIssuePeer are the egress rules to the gateway's Pods at its model and issue
// surfaces' ports, as egress describes them.
var (
	gatewayPeer = fmt.Sprintf(
		"map[kubernetes.io/metadata.name:%s]/map[app.kubernetes.io/instance:%s app.kubernetes.io/name:model-gateway] TCP/%d",
		gatewayNamespace, releaseName, gatewayPort)
	gatewayIssuePeer = fmt.Sprintf(
		"map[kubernetes.io/metadata.name:%s]/map[app.kubernetes.io/instance:%s app.kubernetes.io/name:model-gateway] TCP/%d",
		gatewayNamespace, releaseName, gatewayIssuePort)
)

func TestChart_AdmitsTheConnectorAndThePodWorkspacesToTheGatewayAlone(t *testing.T) {
	on := render(t, gatewayValues...)
	gateway := policy(t, on, "model-gateway")
	if gateway.Namespace != gatewayNamespace {
		t.Errorf("the gateway's NetworkPolicy is in %s, want %s", gateway.Namespace, gatewayNamespace)
	}
	if len(gateway.Spec.Ingress) != 2 {
		t.Fatalf("the gateway admits %d ingress rules, want the connector's and the workspaces'", len(gateway.Spec.Ingress))
	}
	for i, want := range []struct {
		port int
		peer string
	}{
		{gatewayIssuePort, "the connector's Pods"}, {gatewayPort, "the workspace namespace's workspace Pods"},
	} {
		rule := gateway.Spec.Ingress[i]
		if len(rule.Ports) != 1 || rule.Ports[0].Port.IntValue() != want.port || len(rule.From) != 1 {
			t.Fatalf("the gateway's rule %d = %+v, want %s on %d alone", i, rule, want.peer, want.port)
		}
	}
	connectorPeer, workspacePeer := gateway.Spec.Ingress[0].From[0], gateway.Spec.Ingress[1].From[0]
	if connectorPeer.NamespaceSelector == nil || connectorPeer.PodSelector == nil ||
		connectorPeer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != releaseNamespace ||
		connectorPeer.PodSelector.MatchLabels["app.kubernetes.io/name"] != "connector" {
		t.Errorf("the gateway's issue surface admits %+v, want the connector's Pods", connectorPeer)
	}
	if workspacePeer.NamespaceSelector == nil || workspacePeer.PodSelector == nil ||
		workspacePeer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != workspaceNamespace ||
		fmt.Sprint(workspacePeer.PodSelector.MatchExpressions) != "[{garam-bot.garam.sh/workspace Exists []}]" {
		t.Errorf("the gateway's model surface admits %+v, want the workspace namespace's workspace Pods", workspacePeer)
	}
	wantEgress := []string{"0.0.0.0/0[] TCP/443", dnsEgress, apiEgress}
	if got := egress(gateway.Spec.Egress); strings.Join(got, "; ") != strings.Join(wantEgress, "; ") {
		t.Errorf("the gateway's egress = %v, want %v", got, wantEgress)
	}

	if got := egress(policy(t, on, "connector").Spec.Egress); !slices.Contains(got, gatewayIssuePeer) ||
		slices.Contains(got, gatewayPeer) {
		t.Errorf("the connector's egress = %v, want the gateway's issue surface and not its model surface", got)
	}
	off := render(t, workspaceValues...)
	if got := egress(policy(t, off, "connector").Spec.Egress); slices.ContainsFunc(got, func(rule string) bool {
		return strings.Contains(rule, "model-gateway")
	}) {
		t.Errorf("with modelGateway off the connector's egress = %v, with the gateway's Pods", got)
	}

	metrics := policy(t, render(t, append(slices.Clone(gatewayValues), "--set=metrics.enabled=true",
		`--set-json=metrics.from=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}}}]`)...),
		"model-gateway")
	if len(metrics.Spec.Ingress) != 3 || metrics.Spec.Ingress[2].Ports[0].Port.IntValue() != 8080 {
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

func TestChart_SendsTheConnectorToNoIssuerOutsideTheChart(t *testing.T) {
	for name, args := range map[string][]string{
		"naru, gateway off": naruWorkspaceValues, "naru, gateway on": valueSets["naru model gateway"],
	} {
		t.Run(name, func(t *testing.T) {
			objects := render(t, args...)
			for _, arg := range workspaceArgs(t, objects) {
				if strings.HasPrefix(arg, "--naru-") && strings.Contains(arg, "credential") {
					t.Errorf("the naru place is given %s", arg)
				}
			}
			for _, rule := range egress(policy(t, objects, "connector").Spec.Egress) {
				if strings.Contains(rule, "10.50.") {
					t.Errorf("the connector's egress admits %s, an issuer outside the chart", rule)
				}
			}
		})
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
		"without its namespace": {
			[]string{"--set=modelGateway.namespace="},
			"modelGateway.namespace is required",
		},
		"in the release namespace": {
			[]string{"--set=modelGateway.namespace=" + releaseNamespace},
			overlapRefusal,
		},
		"in a watched namespace": {
			[]string{"--set=modelGateway.namespace=game-team"},
			overlapRefusal,
		},
		"where the release namespace is watched, as by default": {
			[]string{"--set-json=watchNamespaces=[]"},
			"modelGateway.enabled needs watchNamespaces that leave out the release namespace",
		},
		"in the workspace namespace": {
			[]string{"--set=modelGateway.namespace=" + workspaceNamespace},
			overlapRefusal,
		},
		"where NetworkPolicy is not enforced": {
			[]string{"--set=workspaces.pod.enforcesNetworkPolicy=false"},
			"modelGateway.enabled needs workspaces.pod.enforcesNetworkPolicy",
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
