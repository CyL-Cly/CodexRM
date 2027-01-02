package agenthost

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/internal/agentcontrol"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/updater"
)

// Desktop exposes only the local operations needed by the authenticated shell.
// Keep connection ownership and policy checks in the existing settings handlers.
func (h *Host) DesktopRelay() (server string, files bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.config.Server, h.config.AllowFileManagement
}

func (h *Host) DesktopConfigure(endpoint agentcontrol.Endpoint, files *bool) error {
	return h.setEndpoint(endpoint, files)
}

func (h *Host) DesktopPair(ctx context.Context) (agentcontrol.Pairing, string, error) {
	return h.createPairing(ctx)
}

func (h *Host) DesktopDevices(ctx context.Context) ([]protocol.ClientInfo, error) {
	a, request, cancel, err := h.current(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	devices, err := a.ListDevices(request)
	for _, device := range devices {
		// A returned clientId must be usable by the matching DELETE route.
		if !validDeviceClientID(device.ClientID) {
			return nil, errors.New("invalid device clientId")
		}
	}
	return devices, err
}

func (h *Host) DesktopUpdate() updater.Snapshot {
	h.mu.Lock()
	u, pending := h.activeUpdater, h.pendingUpdate
	h.mu.Unlock()
	if pending != nil {
		return updater.Snapshot{Phase: "ready", TargetVersion: pending.Manifest.VersionName}
	}
	if u != nil {
		snapshot := u.Snapshot()
		// The persisted phase can outlive the plan discarded at shutdown.
		// Only the in-memory pending plan above can actually be applied.
		if snapshot.Phase == "ready" {
			snapshot.Phase, snapshot.TargetVersion = "idle", ""
		}
		return snapshot
	}
	return updater.Snapshot{Phase: "idle"}
}

// Enable before Run. Otherwise the ordinary Agent ticker would apply even a
// plan prepared by checkForUpdateMode(false) on its very next idle tick.
func (h *Host) DesktopRequireUpdateConfirmation() {
	h.opMu.Lock()
	h.desktopConfirmUpdate = true
	h.opMu.Unlock()
}

func (h *Host) DesktopCheckUpdate() (bool, error) {
	h.DesktopRequireUpdateConfirmation()
	return h.checkForUpdateMode(false)
}

var (
	ErrDesktopNoUpdate   = errors.New("no pending update; check for updates first")
	ErrDesktopUpdateBusy = errors.New("Agent is busy or waiting to retry; apply again later")
)

// The caller guards independent Desktop turns. Reuse the Agent's relay and
// secondary-session idle checks, granting permission for just this attempt.
func (h *Host) DesktopApplyUpdate() error {
	h.opMu.Lock()
	defer h.opMu.Unlock()
	h.mu.Lock()
	pending := h.pendingUpdate != nil
	h.mu.Unlock()
	if !pending {
		return ErrDesktopNoUpdate
	}
	h.desktopConfirmUpdate = false
	defer func() { h.desktopConfirmUpdate = true }()
	if err := h.applyPendingUpdate(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pendingUpdate != nil {
		return ErrDesktopUpdateBusy
	}
	return nil
}

// DesktopCatalog always dispatches the read-only operation, including while
// the relay is offline. No caller-supplied action or body reaches a mutation.
func (h *Host) DesktopCatalog(ctx context.Context) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	a, request, done, err := h.current(ctx)
	var result any
	if err == nil {
		defer done()
		result, err = a.LocalProviderSettings(request, "catalog", nil)
	} else {
		result, err = agent.OfflineProviderSettings(ctx, h.base, "catalog", nil)
	}
	if err != nil {
		return nil, err
	}
	catalog, ok := result.(map[string]any)
	if !ok || catalog == nil {
		return nil, errors.New("invalid provider catalog")
	}
	return catalog, nil
}

func (h *Host) DesktopAction(w http.ResponseWriter, r *http.Request, action string) {
	switch action {
	case "removeDevice":
		r.URL.Path = "/api/devices/" + r.PathValue("id")
		h.devices(w, r)
	case "provider":
		h.providerSettings(w, r)
	case "list", "open", "cancel":
		if !localFileTransferSettings(r) {
			respond(w, http.StatusForbidden, map[string]string{"error": "local transfers unavailable"})
			return
		}
		switch action {
		case "list":
			h.phoneTransferLists(w, r)
		case "open":
			h.openReceivedPhoneTransfer(w, r)
		case "cancel":
			h.cancelPhoneTransfer(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}
