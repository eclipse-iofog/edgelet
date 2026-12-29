package workloadmeta

import (
	"slices"
	"testing"
)

func TestRoleFromMicroservicePrecedence(t *testing.T) {
	if got := RoleFromMicroservice(true, true); got != RoleRouter {
		t.Fatalf("expected router precedence, got %q", got)
	}
	if got := RoleFromMicroservice(false, true); got != RoleNats {
		t.Fatalf("expected nats role, got %q", got)
	}
	if got := RoleFromMicroservice(false, false); got != RoleWorkload {
		t.Fatalf("expected workload role, got %q", got)
	}
}

func TestResolveScope(t *testing.T) {
	tests := []struct {
		name        string
		application string
		want        string
	}{
		{name: "local deploy", application: LocalDeployApplicationName, want: ScopeLocal},
		{name: "application of the Controller", application: "edge-app", want: ScopeManaged},
		{name: "no application", application: "", want: ScopeManaged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveScope(tt.application); got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestBuildLabelsAndEnvScopeIgnoresHostNetwork(t *testing.T) {
	tests := []struct {
		application string
		want        string
	}{
		{application: LocalDeployApplicationName, want: ScopeLocal},
		{application: "edge-app", want: ScopeManaged},
	}
	for _, tt := range tests {
		for _, hostNetwork := range []bool{false, true} {
			in := BuildInput{MicroserviceUUID: "ms-1", ApplicationName: tt.application, HostNetwork: hostNetwork}
			if got := BuildLabels(in)[LabelScope]; got != tt.want {
				t.Errorf("label of %q with hostNetwork=%v: expected %q, got %q", tt.application, hostNetwork, tt.want, got)
			}
			if !slices.Contains(BuildEnv(in), EnvScope+"="+tt.want) {
				t.Errorf("environment of %q with hostNetwork=%v: expected scope %q", tt.application, hostNetwork, tt.want)
			}
		}
	}
}

func TestIsLocalApplicationAndScope(t *testing.T) {
	if !IsLocalApplication(" EDGELET ") {
		t.Fatal("expected local-deploy application to be detected")
	}
	if IsLocalApplication("managed") {
		t.Fatal("expected non-local application")
	}
	if !IsLocalScope("LOCAL") {
		t.Fatal("expected local scope to be detected")
	}
	if IsLocalScope("managed") {
		t.Fatal("expected managed scope not to be local")
	}
}

func TestMicroserviceUIDFromLabels(t *testing.T) {
	labels := map[string]string{
		LabelMicroserviceUID: "  ms-123  ",
	}
	if got := MicroserviceUIDFromLabels(labels); got != "ms-123" {
		t.Fatalf("expected trimmed UID, got %q", got)
	}
}

func TestIsManagedByIofog(t *testing.T) {
	labels := map[string]string{
		LabelAppManagedBy:    ManagedByValue,
		LabelMicroserviceUID: "ms-1",
	}
	if !IsManagedByIofog(labels) {
		t.Fatal("expected labels to be managed by iofog")
	}

	labels[LabelMicroserviceUID] = ""
	if IsManagedByIofog(labels) {
		t.Fatal("expected missing uid to not be managed")
	}
}

func TestIsSystemWorkload(t *testing.T) {
	if !IsSystemWorkload(map[string]string{LabelSystem: "true"}) {
		t.Fatal("expected true for system workload")
	}
	if IsSystemWorkload(map[string]string{LabelSystem: "false"}) {
		t.Fatal("expected false for non-system workload")
	}
}

func TestRoleFromLabelsAndControllerEdgeletRoles(t *testing.T) {
	labels := map[string]string{LabelRole: " Controller "}
	if got := RoleFromLabels(labels); got != RoleController {
		t.Fatalf("expected normalized controller role, got %q", got)
	}
	if !IsControllerRole(labels) {
		t.Fatal("expected controller role detection")
	}
	if IsEdgeletRole(labels) {
		t.Fatal("expected edgelet role false for controller labels")
	}
	if !IsEdgeletRole(map[string]string{LabelRole: RoleEdgelet}) {
		t.Fatal("expected edgelet role detection")
	}
}
