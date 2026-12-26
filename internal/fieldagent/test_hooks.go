package fieldagent

import (
	"context"
	"net/http"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/models"
)

// ResetControllerRegisterStateForTest forgets the registration of the controller.
func ResetControllerRegisterStateForTest() {
	GetInstance().resetControllerRegistration()
}

// HoldProvisioningForTest keeps the provisioning lock, as a running deprovision cleanup
// does, and shortens the time Provision waits for it.
func HoldProvisioningForTest(wait time.Duration) (release func()) {
	fa := GetInstance()
	previous := provisioningLockTimeout
	provisioningLockTimeout = wait
	fa.provisioningMu.Lock()
	fa.deprovisionCleanupActive.Store(true)
	return func() {
		fa.endDeprovisionCleanup()
		provisioningLockTimeout = previous
	}
}

// ConfigureRegisterTestClient wires a test HTTP client for controller/register calls.
func ConfigureRegisterTestClient(baseURL string, httpClient *http.Client) {
	fa := GetInstance()
	fa.apiClient = &APIClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		jwtManager: auth.GetJWTManager(),
	}
}

// ConfigureRegisterTestRuntime wires field agent state for controller register integration tests.
func ConfigureRegisterTestRuntime(ctx context.Context, connected bool) {
	fa := GetInstance()
	if ctx != nil {
		fa.ctx = ctx
	}
	if connected {
		fa.state.SetControllerStatus(models.ControllerStatusOK)
		fa.state.SetControllerVerified(true)
	} else {
		fa.state.SetControllerStatus(models.ControllerStatusNotProvisioned)
		fa.state.SetControllerVerified(false)
	}
}

// SetLatestMicroservicesForTest replaces the microservices of the Controller and returns
// the function that restores them.
func (fa *FieldAgent) SetLatestMicroservicesForTest(microservices []*models.Microservice) (restore func()) {
	previous := fa.GetLatestMicroservices()
	fa.replaceLatestMicroservices(microservices)
	return func() { fa.replaceLatestMicroservices(previous) }
}
