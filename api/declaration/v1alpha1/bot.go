package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Bot is one bot: who it is, the agent harness it works with, the workspaces it attaches and what
// it is permitted to do.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories=garam
// +kubebuilder:printcolumn:name="Harness",type=string,JSONPath=`.spec.agent.harness`
// +kubebuilder:printcolumn:name="Placement",type=string,JSONPath=`.spec.placement`
// +kubebuilder:printcolumn:name="Running",type=string,JSONPath=`.status.conditions[?(@.type=="Running")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="bot.garam.sh/spec-release.v1alpha1=0.6.0"
type Bot struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec BotSpec `json:"spec"`
	// +optional
	Status BotStatus `json:"status,omitzero"`
}

// BotSpec is the declared state of a Bot.
//
// +kubebuilder:validation:XValidation:rule="!has(self.pool) || !has(self.placement) || self.placement != 'Dedicated'",message="a Dedicated bot names no pool"
type BotSpec struct {
	Persona Persona `json:"persona"`
	Agent   Agent   `json:"agent"`

	// Workspaces are the workspaces the bot works in, each under a name unique within the bot.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Workspaces []WorkspaceAttachment `json:"workspaces,omitempty"`

	// +optional
	Permissions Permissions `json:"permissions,omitzero"`

	// Placement is whether the bot shares a pod with other bots of its namespace or has one of its
	// own.
	// +optional
	// +kubebuilder:default=Shared
	Placement Placement `json:"placement,omitempty"`

	// Pool names the BotPool, in the bot's namespace, whose pods a Shared bot runs in.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Pool string `json:"pool,omitempty"`
}

// Persona is who the bot is.
type Persona struct {
	// Role is the bot's role in its organization, in a few words.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Role string `json:"role"`

	// Instructions are the bot's standing instructions, as text.
	// +optional
	// +kubebuilder:validation:MaxLength=65536
	Instructions string `json:"instructions,omitempty"`
}

// Agent is the harness the bot works with.
type Agent struct {
	// Harness names an implementation of garam-bot's agent interface, such as claude-code or codex.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Harness string `json:"harness"`
}

// WorkspaceAttachment attaches one workspace to the bot, either an existing Workspace by reference
// or a new one made from a template.
//
// +kubebuilder:validation:XValidation:rule="has(self.ref) != has(self.template)",message="exactly one of ref and template is set"
type WorkspaceAttachment struct {
	// Name is the attachment's name within the bot.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// +optional
	Ref *WorkspaceRef `json:"ref,omitempty"`

	// +optional
	Template *WorkspaceTemplate `json:"template,omitempty"`
}

// WorkspaceRef attaches an existing Workspace in the bot's namespace.
type WorkspaceRef struct {
	// Name is the Workspace's name.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// +optional
	// +kubebuilder:default=Exclusive
	Access Access `json:"access,omitempty"`
}

// WorkspaceTemplate makes a workspace for the bot alone from a WorkspaceClass.
type WorkspaceTemplate struct {
	// Class names the WorkspaceClass, in the bot's namespace, the workspace is made from.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Class string `json:"class"`

	Lifetime Lifetime `json:"lifetime"`
}

// Access is how a bot holds a Workspace it attaches by reference.
// +kubebuilder:validation:Enum=Exclusive;SharedRead
type Access string

const (
	// AccessExclusive is the one bot that reads and writes the Workspace.
	AccessExclusive Access = "Exclusive"
	// AccessSharedRead is one of any number of bots that only read the Workspace.
	AccessSharedRead Access = "SharedRead"
)

// Lifetime is how long a workspace made from a template lives.
// +kubebuilder:validation:Enum=Session;Bot
type Lifetime string

const (
	// LifetimeSession makes a new workspace for each session and deletes it when the session ends.
	LifetimeSession Lifetime = "Session"
	// LifetimeBot keeps one workspace for as long as the Bot exists.
	LifetimeBot Lifetime = "Bot"
)

// Placement is where the bot's process runs.
// +kubebuilder:validation:Enum=Shared;Dedicated
type Placement string

const (
	// PlacementShared runs the bot in a pod with other bots of its namespace.
	PlacementShared Placement = "Shared"
	// PlacementDedicated runs the bot in a pod of its own.
	PlacementDedicated Placement = "Dedicated"
)

// Permissions are what the bot may do, enforced where the bot acts.
//
// +kubebuilder:validation:XValidation:rule="!has(self.tools) || self.tools.all(t, !has(t.secretRef) || (has(self.secrets) && t.secretRef in self.secrets))",message="a tool's secretRef is one of permissions.secrets"
type Permissions struct {
	// Tools are the tools the bot may call, each named once.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Tools []ToolPermission `json:"tools,omitempty"`

	// Secrets names the Secret keys the bot may use, in the bot's namespace.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	Secrets []SecretKeyRef `json:"secrets,omitempty"`

	// Egress are the hosts the bot may reach, each named once.
	// +optional
	// +listType=map
	// +listMapKey=host
	// +kubebuilder:validation:MaxItems=64
	Egress []EgressPermission `json:"egress,omitempty"`

	// Services are the services the bot's workspace reaches with their own clients, each named once
	// (SVC-1). Added in release 0.6.0.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=8
	Services []ServicePermission `json:"services,omitempty"`
}

// ServicePermission is one service the bot's workspace reaches directly, under the bot's own
// identity, with a short-lived token of the service's audience the place obtains (SVC-2).
type ServicePermission struct {
	// Name is the service, which says how the workspace presents it.
	// +kubebuilder:validation:Enum=codehub
	Name string `json:"name"`

	// Server is the service's deployment: an https URL in the form of a tool's server.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="!self.matches('^https://(([^/:]*[.])?localhost|[^/:]*[.](svc|cluster[.]local|internal))([:/].*)?$')",message="the URL names a host of the place's own network: localhost, *.svc, *.cluster.local or *.internal"
	// +kubebuilder:validation:Pattern=`^https://([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)*[a-z]([-a-z0-9]*[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?(/[-._~%!$&'()*+,;=:@a-zA-Z0-9/]*)?$`
	Server string `json:"server"`

	// Audience is the audience the deployment accepts, which the place's exchange asks for.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[\x21-\x7e]+$`
	Audience string `json:"audience"`
}

// ServiceCodehub is codehub, a code repository the workspace reaches with its CLI ch.
const ServiceCodehub = "codehub"

// ToolPermission is one tool the bot may call: an MCP server, and the credential the place adds to
// each call to it (TOOL-1). A tool with no credential is the garam mode.
//
// +kubebuilder:validation:XValidation:rule="!(has(self.secretRef) && has(self.federated))",message="a tool takes at most one of secretRef and federated"
// +kubebuilder:validation:XValidation:rule="!(has(self.secretRef) || has(self.federated)) || has(self.server)",message="a tool with a credential names its server"
type ToolPermission struct {
	// Name is the tool's name.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Server is the tool's MCP server, over MCP's Streamable HTTP transport: an https URL whose host is
	// a DNS name as an egress host is, never an IP literal nor a host of the place's own network
	// (localhost, *.svc, *.cluster.local, *.internal), with a port of 1 to 65535 where it names one, and
	// no credentials, query or fragment.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="!self.matches('^https://(([^/:]*[.])?localhost|[^/:]*[.](svc|cluster[.]local|internal))([:/].*)?$')",message="the URL names a host of the place's own network: localhost, *.svc, *.cluster.local or *.internal"
	// +kubebuilder:validation:Pattern=`^https://([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)*[a-z]([-a-z0-9]*[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?(/[-._~%!$&'()*+,;=:@a-zA-Z0-9/]*)?$`
	Server string `json:"server,omitempty"`

	// SecretRef is the Secret key whose value is the bearer token the place sends the server. It is
	// one of permissions.secrets.
	// +optional
	SecretRef SecretKeyRef `json:"secretRef,omitempty"`

	// Federated is the exchange at the tool's issuer that gives the token the place sends the server.
	// +optional
	Federated *FederatedCredential `json:"federated,omitempty"`
}

// FederatedCredential is an RFC 8693 token exchange at a tool's own issuer: the place presents a
// token of the bot's own identity, issued for Audience, and sends the server the token it is given.
type FederatedCredential struct {
	// TokenURL is the issuer's token endpoint: an https URL in the form of Server.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="!self.matches('^https://(([^/:]*[.])?localhost|[^/:]*[.](svc|cluster[.]local|internal))([:/].*)?$')",message="the URL names a host of the place's own network: localhost, *.svc, *.cluster.local or *.internal"
	// +kubebuilder:validation:Pattern=`^https://([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)*[a-z]([-a-z0-9]*[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?(/[-._~%!$&'()*+,;=:@a-zA-Z0-9/]*)?$`
	TokenURL string `json:"tokenURL"`

	// Audience is the audience the bot's token is issued for, and the one the exchange names.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[\x21-\x7e]+$`
	Audience string `json:"audience"`

	// Scope is the scope the exchange asks for, space-separated scope tokens as RFC 6749 spells them.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:Pattern=`^[\x21\x23-\x5b\x5d-\x7e]+( [\x21\x23-\x5b\x5d-\x7e]+)*$`
	Scope string `json:"scope,omitempty"`
}

// EgressPermission is one host the bot may reach.
type EgressPermission struct {
	// Host is a DNS name whose last label begins with a letter, so it is never an IP address.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)*[a-z]([-a-z0-9]*[a-z0-9])?$`
	Host string `json:"host"`
}

// ConditionRunning is the Bot condition that is True while the bot's process runs.
const ConditionRunning = "Running"

// ConditionAvailable is the Bot condition that is True while the bot can take a message (STA-2).
const ConditionAvailable = "Available"

// ReasonAvailable is the reason of a True Available condition.
const ReasonAvailable = "Available"

// BotStatus is the observed state of a Bot, written by what runs it.
type BotStatus struct {
	// ObservedGeneration is the generation of the spec the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// BotList is a list of Bots.
//
// +kubebuilder:object:root=true
type BotList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Bot `json:"items"`
}
