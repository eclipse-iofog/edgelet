package fieldagent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/proxy"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/internal/version"
)

// processChanges processes changes from the controller
func (fa *FieldAgent) processChanges(changes map[string]any) bool {
	logging.LogDebug(moduleName, fmt.Sprintf("Starting processChanges with changes: %+v", changes))

	resetChanges := true
	initialization := fa.state.IsInitialization()
	logging.LogDebug(moduleName, fmt.Sprintf("Processing changes with initialization flag: %v", initialization))

	// Process deleteNode change
	if deleteNode, ok := changes["deleteNode"].(bool); ok && deleteNode && !initialization {
		logging.LogDebug(moduleName, "Processing deleteNode change")
		if err := fa.deleteNode(); err != nil {
			logging.LogError(moduleName, "Unable to delete node", err)
			resetChanges = false
		}
	} else {
		// Process other changes

		// Process reboot change
		if reboot, ok := changes["reboot"].(bool); ok && reboot && !initialization {
			logging.LogDebug(moduleName, "Processing reboot change")
			if err := fa.reboot(); err != nil {
				logging.LogError(moduleName, "Unable to perform reboot", err)
				resetChanges = false
			}
		}

		// Process config change -- during initialization too. Skipped there, it was
		// still acknowledged (resetChanges stays true, the controller deletes the
		// row), and a change made after the start-up config read was lost: node-03
		// never got edgeGuardFrequency 0 after a restart whose first change cycles
		// failed against restarting Controllers (2026-10-20). Fetching the config is
		// idempotent, unlike reboot, version and deleteNode, which stay skipped.
		if configChange, ok := changes["config"].(bool); ok && configChange {
			logging.LogDebug(moduleName, "Processing config change")
			if err := fa.getFogConfig(); err != nil {
				logging.LogError(moduleName, "Unable to get config", err)
				resetChanges = false
			}
		}

		// Process version change
		if version, ok := changes["version"].(bool); ok && version && !initialization {
			logging.LogDebug(moduleName, "Processing version change")
			if err := fa.changeVersion(); err != nil {
				logging.LogError(moduleName, "Unable to change version", err)
				resetChanges = false
			}
		}

		// Process registries change
		if registries, ok := changes["registries"].(bool); ok && (registries || initialization) {
			// Dedup the reload the initialization phase does on its own, never a
			// change the controller is reporting: see the microservice branch below
			// for why skipping one is not the same as postponing it.
			if initialization && !registries && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init registries reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, "Processing registries change")
				if err := fa.loadRegistries(false); err != nil {
					logging.LogError(moduleName, "Unable to update registries", err)
					resetChanges = false
				}
			}
		}

		// Process prune change (images + unused local models + unused local
		// Knowledge). Persistent VOLUME data is reclaimed only by explicit
		// volume commands -- unless EDGELET_REMOTE_PRUNE_VOLUMES opts in, which
		// makes the Controller's prune also destroy the volumes of removed
		// workloads.
		if prune, ok := changes["prune"].(bool); ok && prune && !initialization {
			logging.LogDebug(moduleName, "Processing prune change")
			if err := fa.pruneDanglingImages(); err != nil {
				logging.LogError(moduleName, "Unable to prune dangling images", err)
				resetChanges = false
			}
			if err := fa.pruneUnusedLocalModels(); err != nil {
				logging.LogError(moduleName, "Unable to prune unused local models", err)
				resetChanges = false
			}
			if err := fa.pruneUnusedLocalKnowledge(); err != nil {
				logging.LogError(moduleName, "Unable to prune unused local knowledge", err)
				resetChanges = false
			}
			if remotePruneVolumesMode() != remotePruneVolumesOff {
				if err := fa.pruneOrphanVolumes(); err != nil {
					logging.LogError(moduleName, "Unable to prune orphaned persistent volumes", err)
					resetChanges = false
				}
			}
		}

		// Process volumeMounts change
		if volumeMounts, ok := changes["volumeMounts"].(bool); ok && (volumeMounts || initialization) {
			if initialization && !volumeMounts && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init volume mounts reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, "Processing volumeMounts change")
				if err := fa.loadVolumeMounts(); err != nil {
					logging.LogError(moduleName, "Unable to load volume mounts", err)
					resetChanges = false
				}
			}
		}

		// Process models change
		if modelsFlag, ok := changes["models"].(bool); ok && (modelsFlag || initialization) {
			if initialization && !modelsFlag && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init models reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, "Processing models change")
				if err := fa.loadModels(false); err != nil {
					logging.LogError(moduleName, "Unable to update models", err)
					resetChanges = false
				}
			}
		}

		// Process knowledge change
		if knowledgeFlag, ok := changes["knowledge"].(bool); ok && (knowledgeFlag || initialization) {
			if initialization && !knowledgeFlag && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init knowledge reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, "Processing knowledge change")
				if err := fa.loadKnowledge(false); err != nil {
					logging.LogError(moduleName, "Unable to update knowledge", err)
					resetChanges = false
				}
			}
		}

		// Process runtimeClasses change
		if runtimeClassesFlag, ok := changes["runtimeClasses"].(bool); ok && (runtimeClassesFlag || initialization) {
			if initialization && !runtimeClassesFlag && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init runtime classes reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, "Processing runtimeClasses change")
				if err := fa.loadRuntimeClasses(false); err != nil {
					logging.LogError(moduleName, "Unable to update runtime classes", err)
					resetChanges = false
				}
			}
		}

		// Process microservice-related changes
		microserviceConfig, ok := changes["microserviceConfig"].(bool)
		if !ok {
			microserviceConfig = false
		}
		microserviceList, ok := changes["microserviceList"].(bool)
		if !ok {
			microserviceList = false
		}
		microserviceModels, ok := changes["microserviceModels"].(bool)
		if !ok {
			microserviceModels = false
		}
		microserviceKnowledge, ok := changes["microserviceKnowledge"].(bool)
		if !ok {
			microserviceKnowledge = false
		}
		execSessions, ok := changes["execSessions"].(bool)
		if !ok {
			execSessions = false
		}

		if microserviceConfig || microserviceList || microserviceModels || microserviceKnowledge || initialization {
			// The dedup window keeps startup from loading the list twice. It must
			// not swallow a change the controller is reporting: the news lives in
			// the flag, and skipping the reload here still leaves resetChanges
			// true, so the caller acknowledges the change and the controller
			// deletes its ChangeTracking row. Nothing retries, and the node stays
			// out of date until an unrelated change happens to create a new row --
			// measured at 24 minutes in a lab, with the microservice sitting in the
			// controller the whole time and the node's reconcile working off a
			// desired state it never refreshed.
			if initialization && !microserviceConfig && !microserviceList && !microserviceModels && !microserviceKnowledge && fa.shouldSkipInitReload() {
				logging.LogDebug(moduleName, "skipping init microservices reload; reconnect reconcile already completed")
			} else {
				logging.LogDebug(moduleName, fmt.Sprintf("Processing microservice related changes - microserviceConfig: %v, microserviceList: %v, microserviceModels: %v, microserviceKnowledge: %v",
					microserviceConfig, microserviceList, microserviceModels, microserviceKnowledge))

				// One GET microservices for list and/or catalog-only flags.
				microservices, err := fa.loadMicroservices(false)
				if err != nil {
					logging.LogError(moduleName, "Unable to get microservices list", err)
					resetChanges = false
				} else {
					logging.LogDebug(moduleName, fmt.Sprintf("Loaded %d microservices", len(microservices)))

					// Process microservice config changes
					if microserviceConfig {
						logging.LogDebug(moduleName, "Processing microservice config changes")
						if err := fa.processMicroserviceConfig(microservices); err != nil {
							logging.LogError(moduleName, "Unable to update microservices config", err)
							resetChanges = false
						}
					}
				}
			}
		}

		// Process exec sessions changes
		if execSessions {
			logging.LogDebug(moduleName, "Processing exec sessions changes")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			execSessionManager := GetExecSessionManager()
			sessions, err := execSessionManager.FetchExecSessions(ctx)
			cancel()
			if err != nil {
				logging.LogError(moduleName, "Unable to handle exec sessions", err)
				resetChanges = false
			} else {
				execSessionManager.HandleExecSessions(sessions)
			}
		}

		// Process tunnel change
		if tunnel, ok := changes["tunnel"].(bool); ok && tunnel && !initialization {
			logging.LogDebug(moduleName, "Processing tunnel change")
			if err := fa.updateTunnel(); err != nil {
				logging.LogError(moduleName, "Unable to update tunnel", err)
				resetChanges = false
			}
		}

		// Process log sessions changes
		microserviceLogs, ok := changes["microserviceLogs"].(bool)
		if !ok {
			microserviceLogs = false
		}
		fogLogs, ok := changes["fogLogs"].(bool)
		if !ok {
			fogLogs = false
		}
		if microserviceLogs || fogLogs {
			logging.LogDebug(moduleName, fmt.Sprintf("Processing log sessions changes - microserviceLogs: %v, fogLogs: %v", microserviceLogs, fogLogs))
			// Fetch and handle log sessions
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			logSessionManager := GetLogSessionManager()
			sessions, err := logSessionManager.FetchLogSessions(ctx)
			cancel()
			if err != nil {
				logging.LogError(moduleName, "Unable to handle log sessions", err)
				resetChanges = false
			} else {
				logSessionManager.HandleLogSessions(sessions)
			}
		}
	}

	logging.LogDebug(moduleName, fmt.Sprintf("Finished processing changes with resetChanges: %v", resetChanges))
	return resetChanges
}

// deleteNode deletes the current fog node from controller and deprovisions
func (fa *FieldAgent) deleteNode() error {
	logging.LogDebug(moduleName, "start deleting current fog node from controller and make it deprovision")

	ctx, cancel := context.WithTimeout(fa.ctx, 30*time.Second)
	client := fa.getAPIClient()
	var err error
	if client != nil {
		err = client.Delete(ctx, "delete-node")
	} else {
		err = errors.New("api client is not initialized")
	}
	cancel()

	if err != nil {
		logging.LogError(moduleName, "Can't send delete node command", err)
	}

	if depErr := fa.Deprovision(true); depErr != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Deprovision after node deletion failed: %v", depErr))
	}
	logging.LogDebug(moduleName, "Finish deleting current fog node from controller and make it deprovision")
	return err
}

// reboot performs a remote reboot (placeholder - would need system commands)
func (fa *FieldAgent) reboot() error {
	logging.LogInfo(moduleName, "start Remote reboot of Linux machine from IOFog controller")
	// Execute reboot command (requires root privileges)
	// Note: This is a dangerous operation and should be carefully controlled
	output, _, err := utils.ExecuteCommand("sudo reboot")
	if err != nil {
		logging.LogError(moduleName, "Failed to execute reboot command", err)
		return err
	}
	logging.LogInfo(moduleName, "Reboot command executed: "+output)
	logging.LogInfo(moduleName, "Finished Remote reboot of Linux machine from IOFog controller")
	return nil
}

// changeVersion changes the agent version (placeholder)
func (fa *FieldAgent) changeVersion() error {
	logging.LogInfo(moduleName, "Starting change version action")

	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		return nil
	}

	ctx, cancel := context.WithTimeout(fa.ctx, 30*time.Second)
	client := fa.getAPIClient()
	if client == nil {
		cancel()
		return errors.New("api client is not initialized")
	}
	result, err := client.Request(ctx, "version", GET, nil, nil)
	cancel()

	if err != nil {
		return fmt.Errorf("unable to get version command: %w", err)
	}

	// Extract version command from result (flat v3.8 or legacy nested).
	actionData, err := version.NormalizeVersionResponse(result)
	if err != nil {
		return fmt.Errorf("failed to normalize version response: %w", err)
	}
	if actionData == nil {
		logging.LogDebug(moduleName, fmt.Sprintf("Version change result: %+v", result))
		return nil
	}

	versionHandler := version.GetInstance()
	if err := versionHandler.ChangeVersion(actionData); err != nil {
		return fmt.Errorf("failed to change version: %w", err)
	}

	logging.LogInfo(moduleName, "Finished change version operation, received from ioFog controller")
	return nil
}

// updateTunnel updates SSH tunnel configuration
func (fa *FieldAgent) updateTunnel() error {
	logging.LogDebug(moduleName, "Updating SSH tunnel configuration")

	// Get proxy config from controller
	proxyConfig, err := fa.getProxyConfig()
	if err != nil {
		return fmt.Errorf("failed to get proxy config: %w", err)
	}

	if proxyConfig == nil {
		logging.LogDebug(moduleName, "No proxy config received, skipping tunnel update")
		return nil
	}

	// Update SSH proxy manager
	proxyManager := proxy.GetInstance()
	if err := proxyManager.Update(proxyConfig); err != nil {
		return fmt.Errorf("failed to update SSH proxy: %w", err)
	}

	logging.LogDebug(moduleName, "SSH tunnel configuration updated successfully")
	return nil
}

// getProxyConfig gets proxy configuration from controller
func (fa *FieldAgent) getProxyConfig() (map[string]any, error) {
	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		return nil, nil
	}

	// Request tunnel config from controller
	ctx, cancel := context.WithTimeout(fa.ctx, 30*time.Second)
	defer cancel()

	client := fa.getAPIClient()
	if client == nil {
		return nil, errors.New("api client is not initialized")
	}
	response, err := client.Request(ctx, "tunnel", GET, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to request tunnel config: %w", err)
	}

	// Extract tunnel config from response
	if tunnelObj, ok := response["tunnel"].(map[string]any); ok {
		return tunnelObj, nil
	}

	return nil, nil
}

// getFogConfig gets the fog configuration from controller
func (fa *FieldAgent) getFogConfig() error {
	logging.LogInfo(moduleName, "Starting Get ioFog config")

	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		return nil
	}

	if fa.state.IsInitialization() {
		// Post config instead (postFogConfig adopts the fields the control plane owns).
		return fa.postFogConfig()
	}

	ctx, cancel := context.WithTimeout(fa.ctx, 30*time.Second)
	client := fa.getAPIClient()
	if client == nil {
		cancel()
		return errors.New("api client is not initialized")
	}
	configs, err := client.Request(ctx, "config", GET, nil, nil)
	cancel()

	if err != nil {
		return fmt.Errorf("unable to get ioFog config: %w", err)
	}

	// Check for nested config objects (instance-config or agent-config)
	if instanceConfig, ok := configs["instance-config"].(map[string]any); ok {
		configs = instanceConfig
	} else if agentConfig, ok := configs["agent-config"].(map[string]any); ok {
		configs = agentConfig
	}

	// Map controller config keys to agent config keys (short codes)
	configMap := make(map[string]any)

	// Mapping from controller JSON keys to internal short codes (Pot agent-service.js).
	keyMapping := map[string]string{
		"diskLimit":              "d",
		"diskDirectory":          "dl",
		"memoryLimit":            "m",
		"cpuLimit":               "p",
		"controllerUrl":          "a",
		"controllerCert":         "ac",
		"containerEngineUrl":     "cu",
		"containerEngine":        "ce",
		"networkInterface":       "n",
		"logLimit":               "l",
		"logDirectory":           "ld",
		"logFileCount":           "lc",
		"logLevel":               "ll",
		"statusFrequency":        "sf",
		"changeFrequency":        "cf",
		"watchdogEnabled":        "wd",
		"edgeGuardFrequency":     "egf",
		"gpsMode":                "gps",
		"gpsDevice":              "gpsd",
		"gpsScanFrequency":       "gpsf",
		"arch":                   "ft",
		"secureMode":             "sec",
		"pruningFrequency":       "pf",
		"availableDiskThreshold": "dt",
		"upgradeScanFrequency":   "uf",
		"devMode":                "dev",
		"timeZone":               "tz",
	}

	for k, v := range configs {
		if shortKey, ok := keyMapping[k]; ok {
			configMap[shortKey] = v
		}
	}

	// Apply only keys that differ from local config (controller sends full snapshot).
	cfg := config.GetInstance()
	changedMap := cfg.FilterChangedConfigKeys(configMap)
	if len(changedMap) > 0 {
		logging.LogDebug(moduleName, fmt.Sprintf("Applying config changes: %+v", changedMap))
		errorMap := cfg.SetConfig(changedMap)

		if len(errorMap) > 0 {
			logging.LogError(moduleName, fmt.Sprintf("Errors applying config: %+v", errorMap), nil)
		} else {
			logging.LogInfo(moduleName, "Configuration applied successfully")
		}
	} else if len(configMap) > 0 {
		logging.LogDebug(moduleName, "Controller config unchanged; skipping apply")
	} else {
		logging.LogDebug(moduleName, "No matching config fields found to apply")
	}

	logging.LogDebug(moduleName, fmt.Sprintf("Config result: %+v", configs))
	logging.LogInfo(moduleName, "Finished Get ioFog config")
	return nil
}

// adoptControllerGuardFrequency applies the Controller's edgeGuardFrequency locally
// when it differs. Best effort: if the Controller cannot be read, the post goes out
// as before and the next config sync corrects it.
func (fa *FieldAgent) adoptControllerGuardFrequency() {
	client := fa.getAPIClient()
	if client == nil {
		return
	}
	parent := fa.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	configs, err := client.Request(ctx, "config", GET, nil, nil)
	cancel()
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("could not read the Controller's edgeGuardFrequency before the start-up post: %v", err))
		return
	}
	if instanceConfig, ok := configs["instance-config"].(map[string]any); ok {
		configs = instanceConfig
	} else if agentConfig, ok := configs["agent-config"].(map[string]any); ok {
		configs = agentConfig
	}
	want, ok := configs["edgeGuardFrequency"]
	if !ok {
		return
	}
	cfg := config.GetInstance()
	changed := cfg.FilterChangedConfigKeys(map[string]any{"egf": want})
	if len(changed) == 0 {
		return
	}
	if errs := cfg.SetConfig(changed); len(errs) > 0 {
		logging.LogWarn(moduleName, fmt.Sprintf("could not adopt the Controller's edgeGuardFrequency: %+v", errs))
		return
	}
	logging.LogInfo(moduleName, fmt.Sprintf("adopted the Controller's edgeGuardFrequency=%v before the start-up post", want))
}

// postFogConfig posts the node's configuration to the Controller, which is how
// Edgelet tells it what it runs -- except for the hardware watch, which it first
// takes from the Controller.
//
// The agent sends its configuration far more often than it reads the Controller's:
// at start-up (initialization posts instead of getting), after every configuration
// reload -- which happens at every start too -- and on reconnection. Each of those
// posts made the local file win. For edgeGuardFrequency that is a hole in a
// security control. Measured in the lab: editing a node's
// config.yaml to edgeGuardFrequency "0" and restarting Edgelet switched the node's
// EdgeGuard off *and* rewrote the Controller's record to 0 within ten seconds, so
// anyone able to edit the disk -- for instance after moving it to other hardware,
// the very case EdgeGuard exists to catch -- could disable the watch and make the
// control plane say so. The same path switched off the guard of a freshly built
// node at its first reboot: it had been armed seconds after provisioning, before
// it applied the change, and posted its stale local 0 at the next start.
//
// A first version of this fix patched the two initialization call sites and
// changed nothing on a node: the post that ran was the one after the configuration
// reload. So the rule lives here, on every post, and exactly one caller opts out:
// the post right after provisioning (postFogConfigAsProvisioned), which must still
// send the local 0 a deprovision leaves behind, so that a node EdgeGuard removed for
// a hardware change comes back unwatched until a person decides otherwise.
func (fa *FieldAgent) postFogConfig() error {
	fa.adoptControllerGuardFrequency()
	return fa.postFogConfigAsProvisioned()
}

// postFogConfigAsProvisioned posts the local configuration as it is, without
// adopting anything from the Controller. Only for the post right after
// provisioning: see postFogConfig.
func (fa *FieldAgent) postFogConfigAsProvisioned() error {
	logging.LogDebug(moduleName, "Post ioFog config")

	// Check if provisioned and connected
	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		logging.LogDebug(moduleName, "Skipping postFogConfig: not provisioned or not connected")
		return nil
	}

	cfg := config.GetInstance()

	// Parse GPS coordinates
	latitude := 0.0
	longitude := 0.0
	if cfg.GPSCoordinates != "" {
		coords := strings.Split(cfg.GPSCoordinates, ",")
		if len(coords) == 2 {
			if lat, err := strconv.ParseFloat(strings.TrimSpace(coords[0]), 64); err == nil {
				latitude = lat
			}
			if lon, err := strconv.ParseFloat(strings.TrimSpace(coords[1]), 64); err == nil {
				longitude = lon
			}
		}
	}

	// Get network interface name
	networkInterfaceName := cfg.NetworkInterface
	if networkInterfaceName == "" {
		networkInterfaceName = "UNKNOWN"
	}

	// Build config data
	configData := map[string]any{
		"networkInterface":       networkInterfaceName,
		"containerEngineUrl":     cfg.ContainerEngineURL,
		"diskLimit":              cfg.DiskLimit,
		"diskDirectory":          cfg.DiskDirectory,
		"memoryLimit":            cfg.MemoryLimit,
		"cpuLimit":               cfg.CPULimit,
		"logLimit":               cfg.LogLimit,
		"logDirectory":           cfg.LogDirectory,
		"logFileCount":           cfg.LogFileCount,
		"statusFrequency":        cfg.StatusFrequency,
		"changeFrequency":        cfg.ChangeFrequency,
		"watchdogEnabled":        cfg.WatchdogEnabled,
		"edgeGuardFrequency":     cfg.EdgeGuardFrequency,
		"gpsDevice":              cfg.GPSDevice,
		"gpsScanFrequency":       cfg.GPSScanFrequency,
		"gpsMode":                strings.ToLower(cfg.GPSMode),
		"latitude":               latitude,
		"longitude":              longitude,
		"logLevel":               strings.ToUpper(cfg.LogLevel),
		"availableDiskThreshold": cfg.AvailableDiskThreshold,
		"pruningFrequency":       cfg.PruningFrequency,
		"upgradeScanFrequency":   cfg.UpgradeScanFrequency,
	}

	// Use context from FieldAgent (daemon mode) or create new one (CLI mode)
	var ctx context.Context
	var cancel context.CancelFunc
	if fa.ctx != nil {
		ctx, cancel = context.WithTimeout(fa.ctx, 30*time.Second)
	} else {
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	}
	defer cancel()

	client := fa.getAPIClient()
	if client == nil {
		return errors.New("api client is not initialized")
	}
	// Post config using PATCH method
	_, err := client.Request(ctx, "config", PATCH, nil, configData)
	if err != nil {
		logging.LogError(moduleName, "Failed to post fog config to controller", err)
		return err
	}

	logging.LogInfo(moduleName, "Fog config posted to controller successfully")
	return nil
}

// InstanceGPSConfigUpdated sends dedicated GPS config updates to the controller.
func (fa *FieldAgent) InstanceGPSConfigUpdated() error {
	logging.LogDebug(moduleName, "Start ioFog GPS configuration update")
	if err := fa.postGPSConfig(); err != nil {
		logging.LogError(moduleName, "Error posting updated GPS config", err)
		return err
	}
	logging.LogDebug(moduleName, "Finished ioFog GPS configuration update")
	return nil
}

// postGPSConfig posts dedicated GPS coordinates to controller.
func (fa *FieldAgent) postGPSConfig() error {
	logging.LogDebug(moduleName, "Post ioFog GPS config")

	// Check if provisioned and connected
	if fa.NotProvisioned() || !fa.IsControllerConnected(false) {
		logging.LogDebug(moduleName, "Skipping postGPSConfig: not provisioned or not connected")
		return nil
	}

	latitude, longitude, ok := parseGPSCoordinates(config.GetInstance().GPSCoordinates)
	if !ok {
		logging.LogWarn(moduleName, "Skipping postGPSConfig due to invalid or empty gpsCoordinates")
		return nil
	}

	body := map[string]any{
		"latitude":  latitude,
		"longitude": longitude,
	}

	// Use context from FieldAgent (daemon mode) or create new one (CLI mode).
	var ctx context.Context
	var cancel context.CancelFunc
	if fa.ctx != nil {
		ctx, cancel = context.WithTimeout(fa.ctx, 30*time.Second)
	} else {
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	}
	defer cancel()

	client := fa.getAPIClient()
	if client == nil {
		return errors.New("api client is not initialized")
	}
	_, err := client.Request(ctx, "config/gps", PATCH, nil, body)
	if err != nil {
		logging.LogError(moduleName, "Failed to post GPS config to controller", err)
		return err
	}

	logging.LogInfo(moduleName, "GPS config posted to controller successfully")
	return nil
}

func parseGPSCoordinates(raw string) (float64, float64, bool) {
	coords := strings.TrimSpace(raw)
	if coords == "" {
		return 0, 0, false
	}

	parts := strings.Split(coords, ",")
	if len(parts) != 2 {
		return 0, 0, false
	}

	lat, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil {
		return 0, 0, false
	}
	lon, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err != nil {
		return 0, 0, false
	}

	return lat, lon, true
}
