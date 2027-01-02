package desktopapp

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/agentcontrol"
	"github.com/CyL-Cly/CodexRM/internal/agenthost"
	"github.com/CyL-Cly/CodexRM/internal/release"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/updater"
	"github.com/google/uuid"
	"github.com/skip2/go-qrcode"
)

type desktopHost interface {
	Run(context.Context) error
	Configured() bool
	Status() agenthost.Status
	DesktopRelay() (string, bool)
	DesktopConfigure(agentcontrol.Endpoint, *bool) error
	DesktopPair(context.Context) (agentcontrol.Pairing, string, error)
	DesktopDevices(context.Context) ([]protocol.ClientInfo, error)
	DesktopCatalog(context.Context) (map[string]any, error)
	DesktopUpdate() updater.Snapshot
	DesktopCheckUpdate() (bool, error)
	DesktopApplyUpdate() error
	DesktopAction(http.ResponseWriter, *http.Request, string)
}

func (s *server) relay() relayInfo {
	out := relayInfo{State: "unconfigured"}
	if s.host != nil {
		out.Server, out.AllowFileManagement = s.host.DesktopRelay()
		out.Configured = out.Server != ""
		if out.Configured {
			status := s.host.Status()
			out.State, out.Error, out.LastConnectedAt = string(status.State), status.Error, status.LastConnectedAt
			if out.State == "connected" {
				out.DevicesCount = int(s.devices.Load())
			}
		}
	}
	return out
}

func (s *server) update() updateInfo {
	out := updateInfo{Status: "idle", VersionName: release.VersionName}
	if s.host != nil {
		snap := s.host.DesktopUpdate()
		out.Status, out.Error = snap.Phase, snap.Error
		out.Available = snap.Phase == "ready"
		if snap.TargetVersion != "" {
			out.VersionName = snap.TargetVersion
		}
	}
	return out
}

func (s *server) watchHost() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var previous relayInfo
	var update updateInfo
	var refresh time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-tick.C:
			status := s.relay()
			if status.State == "connected" && (previous.State != "connected" || now.After(refresh)) {
				ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
				_, _ = s.listDevices(ctx)
				cancel()
				status = s.relay()
				refresh = now.Add(30 * time.Second)
			}
			if !reflect.DeepEqual(status, previous) {
				s.events.send("relay.status", status)
				previous = status
			}
			if next := s.update(); next != update {
				s.events.send("update.status", next)
				update = next
			}
		}
	}
}

func (s *server) listDevices(ctx context.Context) ([]protocol.ClientInfo, error) {
	devices, err := s.host.DesktopDevices(ctx)
	if err == nil {
		s.devices.Store(int32(len(devices)))
	}
	if devices == nil {
		devices = []protocol.ClientInfo{}
	}
	return devices, err
}

func (s *server) hostRoutes(route func(string, string, http.HandlerFunc)) {
	route("GET", "relay/status", func(w http.ResponseWriter, _ *http.Request) { respond(w, s.relay()) })
	route("PUT", "relay/config", func(w http.ResponseWriter, r *http.Request) {
		if s.host == nil {
			fail(w, 503, "relay configuration unavailable in mock mode")
			return
		}
		var in struct {
			agentcontrol.Endpoint
			AllowFileManagement *bool `json:"allowFileManagement"`
		}
		if !decode(w, r, &in, 16<<10) {
			return
		}
		if err := s.host.DesktopConfigure(in.Endpoint, in.AllowFileManagement); err != nil {
			fail(w, 400, "cannot save relay settings")
			return
		}
		s.devices.Store(0)
		state := s.relay()
		s.events.send("relay.status", state)
		respond(w, state)
	})
	connected := func(w http.ResponseWriter) bool {
		if s.relay().State == "connected" {
			return true
		}
		fail(w, 503, "relay is not connected")
		return false
	}
	route("POST", "relay/pair", func(w http.ResponseWriter, r *http.Request) {
		if !connected(w) {
			return
		}
		pair, link, err := s.host.DesktopPair(r.Context())
		if err != nil {
			fail(w, 503, "pairing unavailable")
			return
		}
		png, err := qrcode.Encode(pair.Link, qrcode.Medium, 224)
		if err != nil {
			fail(w, 500, "cannot encode pairing QR")
			return
		}
		respond(w, object{"code": pair.Code, "url": link, "expiresAt": pair.ExpiresAt, "qrDataUrl": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)})
	})
	route("GET", "relay/devices", func(w http.ResponseWriter, r *http.Request) {
		if s.relay().State != "connected" {
			respond(w, object{"devices": []any{}})
			return
		}
		devices, err := s.listDevices(r.Context())
		if err != nil {
			fail(w, 503, "cannot list devices")
			return
		}
		respond(w, object{"devices": devices})
	})
	route("DELETE", "relay/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		if connected(w) {
			s.host.DesktopAction(w, r, "removeDevice")
		}
	})
	route("GET", "providers", s.providers)
	route("POST", "providers/{action}", s.providers)
	route("GET", "transfers", func(w http.ResponseWriter, r *http.Request) {
		if s.relay().State != "connected" {
			respond(w, object{"inbox": []any{}, "outbox": []any{}})
			return
		}
		s.host.DesktopAction(w, r, "list")
	})
	route("POST", "transfers/{action}", func(w http.ResponseWriter, r *http.Request) {
		action := r.PathValue("action")
		if action != "cancel" && action != "open" {
			fail(w, 400, "unknown transfer action")
			return
		}
		var in struct{ ID, Bucket string }
		if !decode(w, r, &in, 4096) {
			return
		}
		if action == "cancel" && (in.Bucket == "" || in.ID == "") {
			fail(w, 400, "cancel requires bucket and id")
			return
		}
		id, err := uuid.Parse(in.ID)
		if err != nil || id.String() != in.ID {
			fail(w, 400, "transfer id must be a canonical UUID")
			return
		}
		if action == "cancel" {
			bucket, err := hex.DecodeString(in.Bucket)
			if err != nil || len(bucket) != 32 || hex.EncodeToString(bucket) != in.Bucket {
				fail(w, 400, "bucket must contain 64 lowercase hex digits")
				return
			}
			r.SetPathValue("bucket", in.Bucket)
		}
		r.SetPathValue("id", in.ID)
		if connected(w) {
			s.host.DesktopAction(w, r, action)
		}
	})
	route("GET", "update", func(w http.ResponseWriter, _ *http.Request) { respond(w, s.update()) })
	route("POST", "update", s.runUpdate)
}

func (s *server) runUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct{ Action string }
	if !decode(w, r, &body, 4096) {
		return
	}
	if body.Action != "check" && body.Action != "apply" {
		fail(w, 400, "update action must be check or apply")
		return
	}
	if !s.updateMu.TryLock() {
		fail(w, 409, "another update operation is in progress")
		return
	}
	defer s.updateMu.Unlock()
	state := s.update()
	var err error
	if body.Action == "check" {
		if s.host != nil {
			s.events.send("update.status", updateInfo{Status: "checking", VersionName: release.VersionName})
			_, err = s.host.DesktopCheckUpdate()
			state = s.update()
		}
	} else {
		if s.host == nil || !state.Available {
			updateConflict(w, state, agenthost.ErrDesktopNoUpdate)
			return
		}
		err = s.applyUpdate()
		if errors.Is(err, agenthost.ErrDesktopNoUpdate) || errors.Is(err, agenthost.ErrDesktopUpdateBusy) || errors.Is(err, errDesktopBusy) {
			updateConflict(w, s.update(), err)
			return
		}
		state.Status, state.Available = "applying", false
	}
	if err != nil {
		state = s.update()
		state.Status, state.Error = "error", err.Error()
	}
	s.events.send("update.status", state)
	respond(w, state)
}

func updateConflict(w http.ResponseWriter, state updateInfo, err error) {
	state.Error = err.Error()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	respond(w, state)
}

var errDesktopBusy = errors.New("finish or interrupt active desktop turns before applying the update")

func (s *server) applyUpdate() error {
	// Do not race a session replacement or a turn/start RPC. Leave the
	// notification reader unlocked during the host's own idle checks.
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	c, _ := s.current()
	if c != nil {
		c.mu.Lock()
		for _, l := range c.live {
			if l.turn != "" || l.summary.Running || l.mutating {
				c.mu.Unlock()
				return errDesktopBusy
			}
		}
		c.applying = true
		c.mu.Unlock()
	}
	err := s.host.DesktopApplyUpdate()
	if err != nil && c != nil {
		c.mu.Lock()
		c.applying = false
		c.mu.Unlock()
	}
	return err
}

func (s *server) providers(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" || r.Method == "HEAD" || r.PathValue("action") == "refresh" {
		catalog := object{"providers": []any{}, "warnings": []string{}}
		if s.host != nil {
			result, err := s.host.DesktopCatalog(r.Context())
			if err != nil {
				fail(w, 502, "cannot read provider catalog")
				return
			}
			catalog = result
		}
		catalog["ok"] = true
		respond(w, catalog)
		return
	}
	if s.host == nil || !s.host.Configured() {
		fail(w, 503, "provider management is unavailable")
		return
	}
	if r.ContentLength == 0 {
		r.Body = io.NopCloser(strings.NewReader("{}"))
	}
	s.host.DesktopAction(w, r, "provider")
}
