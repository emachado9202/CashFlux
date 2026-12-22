// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/pushnotice"
	"github.com/monstercameron/CashFlux/internal/webpush"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// pushSendTimeout bounds one request to a push service.
	pushSendTimeout = 15 * time.Second
	// pushTTL is how long a push service keeps a notice for a device that is
	// off or offline. A day-old "new transactions" notice is still true.
	pushTTL = 24 * time.Hour
	// pushLabelMax bounds the device label a client may store.
	pushLabelMax = 80
	// pushKeyMax bounds the subscription keys a client may store.
	pushKeyMax = 200
	// pushEndpointMax bounds the endpoint a client may store.
	pushEndpointMax = 2048
)

// PushService registers devices for a workspace's notifications and sends
// them through each browser's push service (docs: internal/webpush).
//
// It is on only when the operator set a contact address (Config.PushContact):
// push services want one with every message, and it must not be guessed.
type PushService struct {
	store   *Store
	cfg     Config
	keys    webpush.Keys
	log     *slog.Logger
	now     func() time.Time
	client  *http.Client
	async   func(func())
	request func(webpush.Subscription, webpush.Keys, string, webpush.Message, time.Time) (*http.Request, error)
}

// NewPushService builds the push service, creating the server's push keys on
// first use. With no contact configured it serves every method as switched
// off and sends nothing.
func NewPushService(store *Store, cfg Config) (*PushService, error) {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	s := &PushService{store: store, cfg: cfg, log: log.With("component", "push"), now: time.Now,
		client: &http.Client{Timeout: pushSendTimeout}, async: func(f func()) { go f() }, request: webpush.Request}
	if store == nil || strings.TrimSpace(cfg.PushContact) == "" {
		return s, nil
	}
	keys, err := store.EnsurePushKeys(time.Now())
	if err != nil {
		return nil, err
	}
	s.keys = keys
	return s, nil
}

func (s *PushService) enabled() bool {
	return s != nil && s.store != nil && s.keys.Valid() && strings.TrimSpace(s.cfg.PushContact) != ""
}

// scope authenticates the caller and resolves the workspace it addresses.
func (s *PushService) scope(ctx context.Context, ws backendrpc.BankWorkspace) (caller AuthUser, owner, workspace string, err error) {
	u, ok := AuthUserFromContext(ctx)
	if !ok || strings.TrimSpace(u.ID) == "" {
		return AuthUser{}, "", "", status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	if !s.enabled() {
		return AuthUser{}, "", "", status.Error(codes.FailedPrecondition, "push notifications are not set up on this server")
	}
	if suspended, err := s.store.IsUserSuspended(u.ID); err != nil {
		return AuthUser{}, "", "", status.Error(codes.Internal, "account status check failed")
	} else if suspended {
		return AuthUser{}, "", "", status.Error(codes.PermissionDenied, "account is suspended")
	}
	workspace = strings.TrimSpace(ws.Workspace)
	if workspace == "" {
		return AuthUser{}, "", "", status.Error(codes.InvalidArgument, "workspace is required")
	}
	owner, err = resolveWorkspaceScope(ctx, s.cfg, s.store, u.ID, ws.Owner, workspace, false)
	if err != nil {
		return AuthUser{}, "", "", err
	}
	return u, owner, workspace, nil
}

// Config reports whether push is set up and the key to subscribe with. It
// answers Enabled=false instead of failing when the server has none.
func (s *PushService) Config(ctx context.Context, req backendrpc.PushConfigRequest) (backendrpc.PushConfigResponse, error) {
	if !s.enabled() {
		if _, ok := AuthUserFromContext(ctx); !ok {
			return backendrpc.PushConfigResponse{}, status.Error(codes.Unauthenticated, "authenticated user is required")
		}
		return backendrpc.PushConfigResponse{}, nil
	}
	caller, owner, workspace, err := s.scope(ctx, req.BankWorkspace)
	if err != nil {
		return backendrpc.PushConfigResponse{}, err
	}
	resp := backendrpc.PushConfigResponse{Enabled: true, PublicKey: s.keys.Public()}
	if endpoint := strings.TrimSpace(req.Endpoint); endpoint != "" {
		sub, ok, err := s.store.pushSubscription(ctx, endpoint)
		if err != nil {
			return backendrpc.PushConfigResponse{}, status.Error(codes.Internal, "read push subscription failed")
		}
		resp.Subscribed = ok && sub.UserID == caller.ID && sub.OwnerID == owner && sub.WorkspaceID == workspace
	}
	return resp, nil
}

// Subscribe registers the caller's browser for a workspace's notifications.
func (s *PushService) Subscribe(ctx context.Context, req backendrpc.PushSubscribeRequest) (backendrpc.PushSubscribeResponse, error) {
	caller, owner, workspace, err := s.scope(ctx, req.BankWorkspace)
	if err != nil {
		return backendrpc.PushSubscribeResponse{}, err
	}
	sub := pushSubscription{Endpoint: strings.TrimSpace(req.Endpoint), UserID: caller.ID, OwnerID: owner, WorkspaceID: workspace,
		P256DH: strings.TrimSpace(req.P256DH), Auth: strings.TrimSpace(req.Auth), Label: strings.TrimSpace(req.Label)}
	if len(sub.Endpoint) > pushEndpointMax || !webpush.AllowedEndpoint(sub.Endpoint) {
		return backendrpc.PushSubscribeResponse{}, status.Error(codes.InvalidArgument, "this browser's push service is not supported")
	}
	if len(sub.P256DH) > pushKeyMax || len(sub.Auth) > pushKeyMax || len(sub.Label) > pushLabelMax {
		return backendrpc.PushSubscribeResponse{}, status.Error(codes.InvalidArgument, "push subscription is not valid")
	}
	// Encrypting proves the keys are usable before a row is kept.
	if _, err := webpush.Encrypt(webpush.Subscription{P256DH: sub.P256DH, Auth: sub.Auth}, nil); err != nil {
		return backendrpc.PushSubscribeResponse{}, status.Error(codes.InvalidArgument, "push subscription is not valid")
	}
	if err := s.store.putPushSubscription(ctx, sub, s.now()); err != nil {
		s.log.Error("store push subscription failed", "err", err)
		return backendrpc.PushSubscribeResponse{}, status.Error(codes.Internal, "store push subscription failed")
	}
	s.log.Info("device subscribed to notifications", "user_id", caller.ID, "workspace", workspace)
	return backendrpc.PushSubscribeResponse{}, nil
}

// Unsubscribe removes the caller's subscription for an endpoint, in whatever
// workspace it was registered. It succeeds when there is none.
func (s *PushService) Unsubscribe(ctx context.Context, req backendrpc.PushUnsubscribeRequest) (backendrpc.PushUnsubscribeResponse, error) {
	u, ok := AuthUserFromContext(ctx)
	if !ok || strings.TrimSpace(u.ID) == "" {
		return backendrpc.PushUnsubscribeResponse{}, status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	if s == nil || s.store == nil {
		return backendrpc.PushUnsubscribeResponse{}, nil
	}
	endpoint := strings.TrimSpace(req.Endpoint)
	if endpoint == "" {
		return backendrpc.PushUnsubscribeResponse{}, status.Error(codes.InvalidArgument, "endpoint is required")
	}
	if err := s.store.deletePushSubscription(ctx, endpoint, u.ID); err != nil {
		s.log.Error("delete push subscription failed", "err", err)
		return backendrpc.PushUnsubscribeResponse{}, status.Error(codes.Internal, "delete push subscription failed")
	}
	return backendrpc.PushUnsubscribeResponse{}, nil
}

// Test sends a test notification to the caller's own registered endpoint.
func (s *PushService) Test(ctx context.Context, req backendrpc.PushTestRequest) (backendrpc.PushTestResponse, error) {
	caller, owner, workspace, err := s.scope(ctx, req.BankWorkspace)
	if err != nil {
		return backendrpc.PushTestResponse{}, err
	}
	sub, ok, err := s.store.pushSubscription(ctx, strings.TrimSpace(req.Endpoint))
	if err != nil {
		return backendrpc.PushTestResponse{}, status.Error(codes.Internal, "read push subscription failed")
	}
	if !ok || sub.UserID != caller.ID || sub.OwnerID != owner || sub.WorkspaceID != workspace {
		return backendrpc.PushTestResponse{}, status.Error(codes.NotFound, "this device is not subscribed")
	}
	return backendrpc.PushTestResponse{Sent: s.send(ctx, sub, pushnotice.Test())}, nil
}

// Notify sends n to every device registered for a workspace, in the
// background, so a slow push service never holds up the caller. Who receives
// it is decided now, not when the device subscribed: a person who lost access
// to the workspace, or whose account is suspended, gets nothing.
func (s *PushService) Notify(owner, workspace string, n pushnotice.Notice) {
	if !s.enabled() {
		return
	}
	s.async(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		subs, err := s.store.pushSubscriptions(ctx, owner, workspace)
		if err != nil {
			s.log.Error("list push subscriptions failed", "err", err)
			return
		}
		sent := 0
		for _, sub := range subs {
			if !s.mayReceive(ctx, sub) {
				continue
			}
			if s.send(ctx, sub, n) {
				sent++
			}
		}
		s.log.Info("notifications sent", "workspace", workspace, "devices", len(subs), "sent", sent)
	})
}

// mayReceive reports whether sub's person still has access to its workspace.
func (s *PushService) mayReceive(ctx context.Context, sub pushSubscription) bool {
	if suspended, err := s.store.IsUserSuspended(sub.UserID); err != nil || suspended {
		return false
	}
	effective, _, err := s.store.ResolveWorkspaceAccess(ctx, sub.UserID, sub.OwnerID, sub.WorkspaceID, false)
	return err == nil && effective == sub.OwnerID
}

// send delivers n to one device and reports whether its push service took
// it. A push service that says the subscription is gone (404 or 410) has
// forgotten the browser, so the row is removed.
func (s *PushService) send(ctx context.Context, sub pushSubscription, n pushnotice.Notice) bool {
	payload, err := n.Payload()
	if err != nil {
		s.log.Error("encode notification failed", "err", err)
		return false
	}
	req, err := s.request(webpush.Subscription{Endpoint: sub.Endpoint, P256DH: sub.P256DH, Auth: sub.Auth}, s.keys, s.cfg.PushContact,
		webpush.Message{Payload: payload, TTL: pushTTL, Topic: pushTopic(n.Tag)}, s.now())
	if err != nil {
		if errors.Is(err, webpush.ErrEndpoint) || errors.Is(err, webpush.ErrSubscription) {
			s.dropSubscription(ctx, sub, "not deliverable")
		}
		s.log.Warn("build notification failed", "err", err)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	resp, err := s.client.Do(req.WithContext(ctx))
	if err != nil {
		s.log.Warn("send notification failed", "err", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return true
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		s.dropSubscription(ctx, sub, "gone")
	default:
		s.log.Warn("push service refused the notification", "status", resp.StatusCode)
	}
	return false
}

func (s *PushService) dropSubscription(ctx context.Context, sub pushSubscription, why string) {
	if err := s.store.deletePushSubscription(context.WithoutCancel(ctx), sub.Endpoint, ""); err != nil {
		s.log.Error("remove push subscription failed", "err", err)
		return
	}
	s.log.Info("push subscription removed", "user_id", sub.UserID, "reason", why)
}

// pushTopic turns a notice's tag into a push Topic, which lets the push
// service replace an undelivered notice with a newer one of the same tag. A
// topic is at most 32 URL-safe characters, so it is a digest of the tag.
func pushTopic(tag string) string {
	if tag == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}
