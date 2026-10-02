package cri

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

func TestWorkloadConfinement(t *testing.T) {
	plain, priv := &models.Microservice{}, &models.Microservice{IsPrivileged: true}

	ctx := &runtimeapi.LinuxContainerSecurityContext{}
	applyWorkloadConfinement(plain, ctx)
	if ctx.Seccomp != nil || ctx.Apparmor != nil {
		t.Fatal("unset, nothing changes: upstream behaviour")
	}

	t.Setenv(EnvWorkloadConfinement, "runtime-default")
	ctx = &runtimeapi.LinuxContainerSecurityContext{}
	applyWorkloadConfinement(plain, ctx)
	if ctx.GetSeccomp().GetProfileType() != runtimeapi.SecurityProfile_RuntimeDefault ||
		ctx.GetApparmor().GetProfileType() != runtimeapi.SecurityProfile_RuntimeDefault {
		t.Fatalf("a plain workload gets both default profiles: %+v", ctx)
	}
	ctx = &runtimeapi.LinuxContainerSecurityContext{Privileged: true}
	applyWorkloadConfinement(priv, ctx)
	if ctx.Seccomp != nil || ctx.Apparmor != nil {
		t.Fatal("a privileged workload is left as it asks")
	}
}
